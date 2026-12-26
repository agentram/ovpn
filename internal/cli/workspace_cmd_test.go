package cli

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/deploy"
	"xraykeeper/internal/doctor"
	"xraykeeper/internal/errtext"
	"xraykeeper/internal/model"
	"xraykeeper/internal/observation"
	"xraykeeper/internal/operations"
	"xraykeeper/internal/sealedfile"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/store/local"
	"xraykeeper/internal/util"
	"xraykeeper/internal/workspacecopy"
)

const copyPassword = "four random words here"

func cheapCopies(t *testing.T) {
	t.Helper()
	costs, wait := copyCosts, copyLockWait
	copyCosts, copyLockWait = sealedfile.Params{Passes: 1, MemoryKiB: 64, Threads: 1}, 0
	t.Cleanup(func() { copyCosts, copyLockWait = costs, wait })
}

func passwordFile(t *testing.T, password string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(path, []byte(password+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func copiesIn(t *testing.T, folder string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(folder, "*"))
	if err != nil {
		t.Fatal(err)
	}
	hidden, _ := filepath.Glob(filepath.Join(folder, ".*"))
	return append(files, hidden...)
}

// TestRestoredWorkspaceManagesTheServers takes a workspace to another computer and works there.
func TestRestoredWorkspaceManagesTheServers(t *testing.T) {
	cheapCopies(t)
	f := newFleet(t)
	drive, password := t.TempDir(), passwordFile(t, copyPassword)
	out := f.mustRun("workspace", "export", drive, "--password-file", password)
	files := copiesIn(t, drive)
	if len(files) != 1 || !copyNames.MatchString(filepath.Base(files[0])) || !strings.Contains(out, "2 servers and 2 users") {
		t.Fatalf("%v\n%s", files, out)
	}
	if raw, err := os.ReadFile(files[0]); err != nil || bytes.Contains(raw, []byte(aliceUUID)) || bytes.Contains(raw, []byte("192.0.2.1")) {
		t.Fatal("the file shows what is in it", err)
	}

	old := f.dir
	f.dir = filepath.Join(t.TempDir(), "new computer", "workspace")
	out = f.mustRun("workspace", "import", files[0], "--password-file", password)
	if !strings.Contains(out, "from one computer only") || !strings.Contains(out, "2 servers and 2 users") {
		t.Errorf("import says:\n%s", out)
	}
	if left := copiesIn(t, filepath.Dir(f.dir)); len(left) != 1 {
		t.Errorf("the import left %v", left)
	}
	if err := os.RemoveAll(old); err != nil {
		t.Fatal(err)
	}

	f.mustRun("user", "disable", "--username", "alice")
	f.mustRun("user", "add", "--username", "carol")
	f.mustRun("deploy", "second")
	for _, server := range []string{"main", "second"} {
		wantNames(t, server, f.serves(server), "bob", "carol")
	}
	if user := f.user("main", "alice"); user == nil || user.Enabled || user.UUID != aliceUUID {
		t.Errorf("alice after the move: %+v", user)
	}
}

func TestImportKeepsWhatIsThere(t *testing.T) {
	cheapCopies(t)
	f := newFleet(t)
	drive, password := t.TempDir(), passwordFile(t, copyPassword)
	f.mustRun("workspace", "export", drive, "--password-file", password)
	file := copiesIn(t, drive)[0]
	f.mustRun("user", "add", "--username", "later")
	present := func() bool { return f.user("main", "later") != nil }
	parent := filepath.Dir(f.dir)

	good, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	damaged := filepath.Join(drive, "damaged.xkcopy")
	if err := os.WriteFile(damaged, good[:len(good)-1], 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.run("workspace", "import", file, "--password-file", password); err == nil || !strings.Contains(err.Error(), "--replace") {
		t.Errorf("a workspace that exists: %v", err)
	}
	for name, c := range map[string]struct{ file, password, code string }{
		"wrong password": {file, passwordFile(t, "another long password"), "COPY_PASSWORD_WRONG"},
		"damaged file":   {damaged, password, "COPY_DAMAGED"},
		"another file":   {password, password, "COPY_NOT_RECOGNIZED"},
	} {
		if _, err := f.run("workspace", "import", c.file, "--password-file", c.password, "--replace"); errtext.Code(err) != c.code {
			t.Errorf("%s: %v", name, err)
		}
		if left := copiesIn(t, parent); len(left) != 1 || !present() {
			t.Errorf("%s: the workspace was touched: %v", name, left)
		}
	}
	unlock, err := observation.Lock(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.run("workspace", "import", file, "--password-file", password, "--replace"); errtext.Code(err) != "WORKSPACE_BUSY" {
		t.Errorf("a workspace in use: %v", err)
	}
	unlock()
	quit := startWorker(t, f.dir)
	if _, err := f.run("workspace", "import", file, "--password-file", password, "--replace"); errtext.Code(err) != "WORKSPACE_BUSY" {
		t.Errorf("Desk is open and does nothing: %v", err)
	}
	quit()
	if out := f.mustRun("--dry-run", "workspace", "import", file, "--password-file", password); !strings.Contains(out, "complete") || !present() {
		t.Errorf("a check of the file:\n%s", out)
	}

	f.mustRun("workspace", "import", file, "--password-file", password, "--replace")
	if present() {
		t.Error("the copy did not take the place of the workspace")
	}
	kept, _ := filepath.Glob(f.dir + "-before-import-*")
	if len(kept) != 1 {
		t.Fatalf("the previous workspace is gone: %v", copiesIn(t, parent))
	}
	f.dir = kept[0]
	if !present() {
		t.Error("the previous workspace is not complete")
	}
}

func TestImportNeverTakesTheFolderOfOtherFiles(t *testing.T) {
	cheapCopies(t)
	f := newFleet(t)
	drive, password := t.TempDir(), passwordFile(t, copyPassword)
	f.mustRun("workspace", "export", drive, "--password-file", password)
	file := copiesIn(t, drive)[0]
	f.dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(f.dir, "photo.jpg"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.run("workspace", "import", file, "--password-file", password, "--replace"); err == nil || !strings.Contains(err.Error(), "other files") {
		t.Errorf("a folder with other files: %v", err)
	}
	home := util.HomeDir()
	if err := os.WriteFile(filepath.Join(home, "xraykeeper.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(filepath.Join(home, "xraykeeper.db"))
	f.dir = home
	if _, err := f.run("workspace", "import", file, "--password-file", password, "--replace"); err == nil || !strings.Contains(err.Error(), "other files") {
		t.Errorf("the home folder: %v", err)
	}
	f.dir = t.TempDir()
	f.mustRun("workspace", "import", file, "--password-file", password)
	if f.user("main", "alice") == nil {
		t.Error("an empty folder was not used")
	}
}

func TestScheduledExport(t *testing.T) {
	cheapCopies(t)
	f := newFleet(t)
	drive, password := t.TempDir(), passwordFile(t, copyPassword)
	foreign := filepath.Join(drive, "xraykeeper-00000000-20200101T000000Z.xkcopy")
	for _, name := range []string{foreign, filepath.Join(drive, "photo.jpg")} {
		if err := os.WriteFile(name, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f.mustRun("workspace", "export", drive, "--password-file", password, "--keep", "2")
	st := f.open()
	id, err := st.CopyID(context.Background(), "unused")
	if err := errors.Join(err, st.Close()); err != nil {
		t.Fatal(err)
	}
	for _, stamp := range []string{"20250101T000000Z", "20250102T000000Z", "20990101T000000Z"} {
		if err := os.WriteFile(filepath.Join(drive, "xraykeeper-"+id+"-"+stamp+".xkcopy"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	latest := filepath.Join(drive, "xraykeeper-"+id+"-20250102T000000Z.xkcopy")
	if err := pruneCopies(latest, id, 2); err != nil {
		t.Fatal(err)
	}
	if left := copiesIn(t, drive); len(left) != 4 {
		t.Errorf("left %v", left)
	}
	// The dates after the new copy are wrong, so those copies go before a real older one.
	for _, path := range []string{latest, foreign, filepath.Join(drive, "xraykeeper-"+id+"-20250101T000000Z.xkcopy")} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("removed %s", path)
		}
	}

	for name, args := range map[string][]string{
		"a drive that is not connected": {filepath.Join(drive, "usb")},
		"a file that exists":            {filepath.Join(drive, "photo.jpg")},
		"the workspace itself":          {f.dir},
		"a folder of the workspace":     {filepath.Join(f.dir, "operations")},
		"keep for one file":             {filepath.Join(drive, "one.xkcopy"), "--keep", "2"},
	} {
		if _, err := f.run(append([]string{"workspace", "export", "--password-file", password}, args...)...); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := f.run("workspace", "export", drive, "--password-file", passwordFile(t, "short")); err == nil {
		t.Error("a short password was accepted")
	}
	if _, err := f.run("workspace", "export", drive); err == nil || !strings.Contains(err.Error(), "--password-file") {
		t.Errorf("without a terminal and a password: %v", err)
	}
	err = operations.WithWriter(f.dir, func() error {
		_, err := f.run("workspace", "export", drive, "--password-file", password)
		return err
	})
	if errtext.Code(err) != "WORKSPACE_BUSY" {
		t.Errorf("while another command changes the workspace: %v", err)
	}
	if left := copiesIn(t, drive); len(left) != 4 {
		t.Errorf("a failed export left %v", left)
	}
	f.dir = filepath.Join(t.TempDir(), "none")
	if _, err := f.run("workspace", "export", drive, "--password-file", password); err == nil || !strings.Contains(err.Error(), "no workspace") {
		t.Errorf("without a workspace: %v", err)
	}
	if _, err := os.Stat(f.dir); err == nil {
		t.Error("the export created a workspace")
	}
}

// typed answers the questions of a person at a terminal.
func typed(t *testing.T, dir, answers string, passwords ...string) (*workspaceCopy, *bytes.Buffer) {
	t.Helper()
	var out bytes.Buffer
	return &workspaceCopy{App: &App{ctx: context.Background(), dataDir: dir, writer: &out}, answers: bufio.NewReader(strings.NewReader(answers)),
		readPassword: func() (string, error) {
			if len(passwords) == 0 {
				return "", errors.New("nothing more to type")
			}
			password := passwords[0]
			passwords = passwords[1:]
			return password, nil
		}}, &out
}

func TestExportAndImportAtATerminal(t *testing.T) {
	cheapCopies(t)
	f := newFleet(t)
	key := filepath.Join(t.TempDir(), "id_test")
	if err := os.WriteFile(key, []byte("private key"), 0o600); err != nil {
		t.Fatal(err)
	}
	st := f.open()
	if err := errors.Join(st.SetSSHFiles(context.Background(), f.servers["main"], key, ""), st.Close()); err != nil {
		t.Fatal(err)
	}
	drive := t.TempDir()
	c, out := typed(t, f.dir, "maybe\nyes\n", "short", copyPassword, "a different one", copyPassword, copyPassword)
	if err := c.export(nil, drive); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "id_test (main)") || strings.Contains(out.String(), copyPassword) {
		t.Errorf("export says:\n%s", out)
	}
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(t.TempDir(), "workspace")
	c, out = typed(t, target, "", "wrong password one", copyPassword)
	if err := c.restore(nil, copiesIn(t, drive)[0]); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	st, err := local.OpenReadOnly(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	servers, err := st.SSHAccess(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(servers[0].SSHIdentityFile); err != nil || string(raw) != "private key" {
		t.Errorf("the key of main: %q, %v", raw, err)
	}
	c, _ = typed(t, filepath.Join(t.TempDir(), "other"), "", "wrong password one", "wrong password two", "wrong password 3", copyPassword)
	if err := c.restore(nil, copiesIn(t, drive)[0]); errtext.Code(err) != "COPY_PASSWORD_WRONG" {
		t.Errorf("after three attempts: %v", err)
	}
}

// TestImportChecksAgainBeforeTheSwap opens the workspace elsewhere while the password is typed.
func TestImportChecksAgainBeforeTheSwap(t *testing.T) {
	cheapCopies(t)
	f := newFleet(t)
	drive := t.TempDir()
	f.mustRun("workspace", "export", drive, "--password-file", passwordFile(t, copyPassword))
	c, _ := typed(t, f.dir, "")
	c.replace = true
	unlock := func() {}
	c.readPassword = func() (string, error) {
		var err error
		unlock, err = observation.Lock(f.dir)
		return copyPassword, err
	}
	err := c.restore(nil, copiesIn(t, drive)[0])
	unlock()
	if errtext.Code(err) != "WORKSPACE_BUSY" {
		t.Errorf("got %v", err)
	}
	if left := copiesIn(t, filepath.Dir(f.dir)); len(left) != 1 {
		t.Errorf("left %v", left)
	}
}

func TestDoctorTellsTheAgeOfTheLastCopy(t *testing.T) {
	app := newTestAppWithServer(t, false)
	if check := app.checkWorkspaceCopy(); check.Status != doctor.StatusPass || !strings.Contains(check.Message, "no copy") {
		t.Errorf("a new workspace: %+v", check)
	}
	for days, want := range map[int]doctor.Status{3: doctor.StatusPass, 31: doctor.StatusWarn} {
		if err := app.store.SetLastCopy(app.ctx, time.Now().Add(-time.Duration(days)*24*time.Hour-time.Minute)); err != nil {
			t.Fatal(err)
		}
		check := app.checkWorkspaceCopy()
		if check.Status != want || !strings.Contains(check.Message, counted(days, "day")+" ago") || check.Hint == "" {
			t.Errorf("%d days: %+v", days, check)
		}
	}
	if err := app.store.SetLastCopy(app.ctx, time.Now().Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if check := app.checkWorkspaceCopy(); check.Status != doctor.StatusWarn || !strings.Contains(check.Message, "clock") {
		t.Errorf("a copy from the future: %+v", check)
	}
}

func TestSwapPutsTheOldWorkspaceBack(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses modes of folders")
	}
	place := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(place, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(place, "xraykeeper.db"), []byte("present"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := swapWorkspace(filepath.Join(t.TempDir(), "gone"), place, true); err == nil {
		t.Fatal("a swap without a new workspace succeeded")
	}
	if raw, err := os.ReadFile(filepath.Join(place, "xraykeeper.db")); err != nil || string(raw) != "present" {
		t.Errorf("the present workspace after a failed swap: %q, %v", raw, err)
	}
	if left := copiesIn(t, filepath.Dir(place)); len(left) != 1 {
		t.Errorf("left %v", left)
	}
}

// startWorker runs the worker of Desk until quit.
func startWorker(t *testing.T, dir string) (quit func()) {
	t.Helper()
	in, hold := io.Pipe()
	answers, out := io.Pipe()
	cmd := NewRootCmd()
	cmd.SetArgs([]string{"--data-dir", dir, "machine", "--stdio", "--protocol", "1"})
	cmd.SetIn(in)
	cmd.SetOut(out)
	done := make(chan error, 1)
	go func() { done <- cmd.Execute() }()
	if _, err := io.WriteString(hold, `{"id":"hello","method":"engine.hello","params":{"protocolVersion":1}}`+"\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := bufio.NewReader(answers).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	return func() {
		_ = hold.Close()
		go func() { _, _ = io.Copy(io.Discard, answers) }()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

// TestWorkerMarksAWorkspaceThatAppearsLater starts Desk before there is a workspace.
func TestWorkerMarksAWorkspaceThatAppearsLater(t *testing.T) {
	period := attachPeriod
	attachPeriod = time.Millisecond
	dir := filepath.Join(t.TempDir(), "workspace")
	quit := startWorker(t, dir)
	defer func() { quit(); attachPeriod = period }()
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); operations.CheckDetached(dir) == nil; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the workspace is not marked as open")
		}
	}
}

// TestImportAfterDeskWasOpenedFirst has only what the first start of Desk makes.
func TestImportAfterDeskWasOpenedFirst(t *testing.T) {
	cheapCopies(t)
	f := newFleet(t)
	drive, password := t.TempDir(), passwordFile(t, copyPassword)
	f.mustRun("workspace", "export", drive, "--password-file", password)
	file := copiesIn(t, drive)[0]
	f.dir = filepath.Join(t.TempDir(), "workspace")
	service := operations.New(context.Background(), f.dir, &deskControl{dataDir: f.dir, template: f.app(nil)})
	_, _ = service.List()
	service.Close()
	if err := operations.WithWriter(f.dir, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if left := copiesIn(t, f.dir); len(left) != 1 || filepath.Base(left[0]) != "operations" {
		t.Fatalf("Desk made %v", left)
	}
	f.mustRun("workspace", "import", file, "--password-file", password)
	if f.user("main", "alice") == nil {
		t.Error("the copy was not restored")
	}
	kept, _ := filepath.Glob(f.dir + "-before-import-*")
	if len(kept) != 1 {
		t.Errorf("the folder was not kept: %v", copiesIn(t, filepath.Dir(f.dir)))
	}
}

// TestImportChecksAnEmptyPlaceAgain lets another program make a workspace while the password is typed.
func TestImportChecksAnEmptyPlaceAgain(t *testing.T) {
	cheapCopies(t)
	f := newFleet(t)
	drive := t.TempDir()
	f.mustRun("workspace", "export", drive, "--password-file", passwordFile(t, copyPassword))
	target := filepath.Join(t.TempDir(), "workspace")
	c, _ := typed(t, target, "")
	c.readPassword = func() (string, error) {
		st, err := local.Open(context.Background(), target)
		if err != nil {
			return "", err
		}
		return copyPassword, st.Close()
	}
	if err := c.restore(nil, copiesIn(t, drive)[0]); err == nil || !strings.Contains(err.Error(), "--replace") {
		t.Errorf("got %v", err)
	}
	if left := copiesIn(t, filepath.Dir(target)); len(left) != 1 {
		t.Errorf("left %v", left)
	}
}

func TestExportReadsTheServersAfterTheQuestions(t *testing.T) {
	cheapCopies(t)
	f := newFleet(t)
	key := filepath.Join(t.TempDir(), "id_test")
	if err := os.WriteFile(key, []byte("private key"), 0o600); err != nil {
		t.Fatal(err)
	}
	during := func(change func(*local.Store) error) (string, error) {
		drive := t.TempDir()
		c, _ := typed(t, f.dir, "no\nno\n")
		c.readPassword = func() (string, error) {
			st := f.open()
			return copyPassword, errors.Join(change(st), st.Close())
		}
		err := c.export(nil, drive)
		if files := copiesIn(t, drive); len(files) == 1 {
			return files[0], err
		}
		return "", err
	}
	file, err := during(func(st *local.Store) error {
		srv, err := st.GetServerByName(context.Background(), "second")
		if err != nil {
			return err
		}
		srv.Host = "192.0.2.77"
		return st.UpdateServer(context.Background(), srv)
	})
	if err != nil {
		t.Fatal(err)
	}
	c, _ := typed(t, filepath.Join(t.TempDir(), "workspace"), "", copyPassword)
	if err := c.restore(nil, file); err != nil {
		t.Fatal(err)
	}
	st, err := local.OpenReadOnly(context.Background(), c.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if servers, err := st.SSHAccess(context.Background()); err != nil || servers[1].Host != "192.0.2.77" {
		t.Errorf("the copy has %+v, %v", servers, err)
	}

	file, err = during(func(st *local.Store) error {
		return st.SetSSHFiles(context.Background(), f.servers["main"], key, "")
	})
	if errtext.Code(err) != "STALE_PLAN" || file != "" {
		t.Errorf("a new key outside the workspace: %q, %v", file, err)
	}
}

func TestExportLeavesNothingUnencrypted(t *testing.T) {
	cheapCopies(t)
	f := newFleet(t)
	scratch := isolateTempDir(t)
	stale := filepath.Join(f.dir, "work", "copy-1")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	password := passwordFile(t, copyPassword)
	drive := t.TempDir()
	f.mustRun("workspace", "export", drive, "--password-file", password)
	if left := copiesIn(t, filepath.Join(f.dir, "work")); len(left) != 0 {
		t.Errorf("the export left %v", left)
	}

	// A stage of an interrupted import goes after a day. A workspace that was put aside stays.
	target := filepath.Join(t.TempDir(), "workspace")
	day := time.Now().Add(-25 * time.Hour)
	for name, content := range map[string]string{"workspace-import-1": "xraykeeper.db", "workspace-import-2": "photo.jpg", "workspace-before-import-20250101T000000Z": "xraykeeper.db", "workspace-import-3": "xraykeeper.db"} {
		dir := filepath.Join(filepath.Dir(target), name)
		if err := errors.Join(os.Mkdir(dir, 0o700), os.WriteFile(filepath.Join(dir, content), nil, 0o600)); err != nil {
			t.Fatal(err)
		}
		if name != "workspace-import-3" {
			if err := os.Chtimes(dir, day, day); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.dir = target
	f.mustRun("workspace", "import", copiesIn(t, drive)[0], "--password-file", password)
	var names []string
	for _, path := range copiesIn(t, filepath.Dir(target)) {
		names = append(names, filepath.Base(path))
	}
	if got := strings.Join(names, " "); got != "workspace workspace-before-import-20250101T000000Z workspace-import-2 workspace-import-3" {
		t.Errorf("next to the workspace: %s", got)
	}
	assertNoScratch(t, "export and import", scratch)
}

func TestImportedWorkspaceGetsItsOwnCopyName(t *testing.T) {
	cheapCopies(t)
	f := newFleet(t)
	drive, password := t.TempDir(), passwordFile(t, copyPassword)
	f.mustRun("workspace", "export", drive, "--password-file", password)
	first := copiesIn(t, drive)[0]
	f.dir = filepath.Join(t.TempDir(), "workspace")
	f.mustRun("workspace", "import", first, "--password-file", password)
	f.mustRun("workspace", "export", drive, "--password-file", password, "--keep", "1")
	if files := copiesIn(t, drive); len(files) != 2 {
		t.Errorf("the new computer removed the copy of the old one: %v", files)
	}
}

func TestSecretKeyAdviceKeepsTheOtherWorkspace(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	target := t.TempDir()
	st, err := local.Open(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServer(context.Background(), &model.Server{Name: "main", Host: "192.0.2.1", Domain: "vpn.example.test", SSHUser: "root", SSHPort: 22, XrayVersion: "26.1.1",
		RealityPrivateKey: "enc:v1:bm90IG91cnM", RealityPublicKey: "b", RealityShortIDs: "ab", RealityServerName: "example.test", RealityTarget: "example.test:443", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	c, _ := typed(t, target, "")
	if err := c.checkActiveKey(target); err == nil || !strings.Contains(err.Error(), "there") || strings.Contains(err.Error(), "Do not replace") {
		t.Errorf("without a key: %v", err)
	}
	usual := filepath.Join(home, ".xraykeeper", "secret.key")
	if err := errors.Join(os.Mkdir(filepath.Dir(usual), 0o700), os.WriteFile(usual, []byte(strings.Repeat("0f", 32)), 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := c.checkActiveKey(target); err == nil || !strings.Contains(err.Error(), "Do not replace it") || !strings.Contains(err.Error(), "XRAYKEEPER_SECRET_KEY") {
		t.Errorf("with the key of another workspace: %v", err)
	}
}

func TestQuotedValues(t *testing.T) {
	for value, want := range map[string]string{"main": "main", "2001:db8::1": "2001:db8::1", "$(x)": "'$(x)'", "a b": "'a b'", "": "''", "~x": "'~x'"} {
		if got := quoted(value); got != want {
			t.Errorf("%q: %s", value, got)
		}
	}
}

// TestImportHoldsSubscriptions checks that an old copy does not replace the subscriptions on the
// server before the operator says so.
func TestImportHoldsSubscriptions(t *testing.T) {
	cheapCopies(t)
	clearRenderEnv(t)
	app, srv := openUpgradeFixture(t)
	app.dryRun = false
	writeDeliveryFixture(t, app.dataDir)
	if err := errors.Join(app.store.SetSubscriptionDelivery(app.ctx, srv.ID, true), markDeliveryPending(app.deliveryPendingPath())); err != nil {
		t.Fatal(err)
	}
	drive, target := t.TempDir(), filepath.Join(t.TempDir(), "workspace")
	c, _ := typed(t, app.dataDir, "no\n", copyPassword, copyPassword)
	if err := c.export(nil, drive); err != nil {
		t.Fatal(err)
	}
	c, out := typed(t, target, "", copyPassword)
	if err := c.restore(nil, copiesIn(t, drive)[0]); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Subscriptions are not sent to edge yet") || !strings.Contains(out.String(), "get access again") {
		t.Errorf("import says:\n%s", out)
	}

	st, err := local.Open(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	restored := &App{ctx: context.Background(), dataDir: target, store: st, writer: io.Discard}
	host := &fakeDeliveryHost{}
	host.install(t, restored, srv.Host)
	if restored.deliveryPending() {
		t.Error("the copy carried a waiting push")
	}
	// What Desk does by itself, also after a change that is waiting to be sent.
	if err := markDeliveryPending(restored.deliveryPendingPath()); err != nil {
		t.Fatal(err)
	}
	for _, changed := range []bool{false, true} {
		if err := restored.refreshDelivery(changed, false); err != nil {
			t.Error(err)
		}
	}
	if err := restored.pushSubscriptionDelivery(); errtext.Code(err) != "DELIVERY_HELD" {
		t.Errorf("a push for one user: %v", err)
	}
	if err := restored.verifyManagedDelivery(context.Background(), "https://vpn.example.test", "link"); errtext.Code(err) != "DELIVERY_HELD" {
		t.Errorf("a new link: %v", err)
	}
	if err := restored.deliverSubscriptionInfo(); errtext.Code(err) != "DELIVERY_HELD" {
		t.Errorf("a new contact: %v", err)
	}
	if len(host.copies) != 0 {
		t.Fatalf("subscriptions were sent: %v", host.copies)
	}
	held := func() bool {
		restored.remoteHTTPHook = func(model.Server, string, string, any) ([]byte, error) { return nil, errors.New("no agent") }
		plain := restored.remoteExecHook
		restored.remoteExecHook = func(ssh.Config, time.Duration, string) (ssh.Result, error) {
			return ssh.Result{}, errors.New("no server")
		}
		defer func() { restored.remoteExecHook = plain }()
		report, _ := restored.runDoctor(srv.Name, doctorOptions{})
		return slices.ContainsFunc(report.Checks, func(check doctor.Check) bool {
			return check.Name == "Subscriptions after an import" && check.Status == doctor.StatusWarn
		})
	}
	if !held() {
		t.Error("doctor does not tell that subscriptions wait")
	}

	// A failed confirmation confirms nothing.
	host.fail = errors.New("connection refused")
	if err := restored.pushConfirmedDelivery(); err == nil {
		t.Error("a failed push succeeded")
	}
	host.fail = nil
	if still, err := st.DeliveryHeld(context.Background()); err != nil || !still {
		t.Errorf("released after a failed push: %v", err)
	}
	if err := restored.refreshDelivery(false, true); err != nil {
		t.Fatal(err)
	}
	if len(host.copies) != 1 || held() {
		t.Errorf("after the confirmation: %d copies", len(host.copies))
	}
	if err := restored.refreshDelivery(true, false); err != nil || len(host.copies) != 2 {
		t.Errorf("automatic copies do not work again: %v", err)
	}
}

// TestImportOfADatabaseFromAnEarlierRelease restores a copy with the database of 1.11.2 as it was.
func TestImportOfADatabaseFromAnEarlierRelease(t *testing.T) {
	cheapCopies(t)
	clearRenderEnv(t)
	dump, err := os.ReadFile(filepath.Join(upgradeFixtureDir, "ovpn-state.sql"))
	if err != nil {
		t.Fatal(err)
	}
	old := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(old, "xraykeeper.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(string(dump))
	var version int
	if err := errors.Join(err, db.QueryRow(`PRAGMA user_version`).Scan(&version), db.Close()); err != nil || version != 0 {
		t.Fatalf("version %d, %v", version, err)
	}
	migrated, _ := openUpgradeFixture(t)
	servers, err := migrated.store.SSHAccess(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	job, err := workspacecopy.Prepare(old, servers, "")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "old.xkcopy")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := sealedfile.NewWriter(file, []byte(copyPassword), copyCosts)
	if err != nil {
		t.Fatal(err)
	}
	_, err = job.Write(context.Background(), sealed, t.TempDir(), time.Now(), false)
	if err := errors.Join(err, sealed.Close(), file.Close()); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "workspace")
	c, _ := typed(t, target, "", copyPassword)
	if err := c.restore(nil, path); err != nil {
		t.Fatal(err)
	}
	st, err := local.Open(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv, err := st.GetServerByName(context.Background(), "edge")
	if err != nil {
		t.Fatal(err)
	}
	app := &App{ctx: context.Background(), dataDir: target, store: st, remoteHTTPHook: quotaStatusHook()}
	app.remoteExecHook = func(_ ssh.Config, _ time.Duration, command string) (ssh.Result, error) {
		if strings.Contains(command, "CERT_END") {
			return ssh.Result{Stdout: "CERT_END=1\n"}, nil // the certificate is not from XrayKeeper
		}
		return ssh.Result{}, errors.New("no server")
	}
	got := renderFixtureConfig(t, app, *srv)
	dropStatsUserOnline(t, got)
	if want := golden1112Config(t); !reflect.DeepEqual(got, want) {
		t.Errorf("the configuration changed:\n%s", strings.Join(jsonDiffPaths("", want, got), "\n"))
	}
	checkFixtureLinks(t, app, *srv)
}

// TestEncryptedWorkspaceKeepsKeysAndLinks runs in a process of its own: a process reads the secret
// key only once.
func TestEncryptedWorkspaceKeepsKeysAndLinks(t *testing.T) {
	const child = "XRAYKEEPER_TEST_ENCRYPTED"
	if os.Getenv(child) == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestEncryptedWorkspaceKeepsKeysAndLinks$", "-test.v")
		cmd.Env = append(os.Environ(), child+"=yes")
		if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "links are the same") {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	cheapCopies(t)
	clearRenderEnv(t)
	secret := strings.Repeat("0f", 32)
	usual := filepath.Join(util.DefaultDataDir(), "secret.key")
	if err := errors.Join(os.MkdirAll(filepath.Dir(usual), 0o700), os.WriteFile(usual, []byte(secret), 0o600)); err != nil {
		t.Fatal(err)
	}
	f := newFleet(t)
	seed := make([]byte, 64)
	st := f.open()
	ids := []int64{f.servers["main"], f.servers["second"]}
	client := model.VLESSEncryptionClientPrefix + base64.RawURLEncoding.EncodeToString(make([]byte, 1184))
	if err := st.SetVLESSEncryptionForServers(context.Background(), ids, client, model.VLESSEncryptionServerPrefix+base64.RawURLEncoding.EncodeToString(seed)); err != nil {
		t.Fatal(err)
	}
	srv, err := st.GetServerByName(context.Background(), "main")
	if err != nil {
		t.Fatal(err)
	}
	srv.EnabledProfiles = strings.Join([]string{model.TransportProfileRealityTCPVision, model.TransportProfileVLESSEncXHTTP}, ",")
	if err := errors.Join(st.UpdateServer(context.Background(), srv), st.Close()); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(f.dir, "xraykeeper.db")); err != nil || !bytes.Contains(raw, []byte("enc:v1:")) {
		t.Fatalf("the database is not encrypted: %v", err)
	}
	state := func() string {
		st := f.open()
		defer st.Close()
		srv, err := st.GetServerByName(context.Background(), "main")
		if err != nil {
			t.Fatal(err)
		}
		lines := []string{srv.RealityPrivateKey, srv.RealityPublicKey, srv.RealityShortIDs, srv.VLESSServerDecryption, srv.VLESSClientEncryption}
		for _, name := range []string{"alice", "bob"} {
			user, err := st.GetUser(context.Background(), srv.ID, name)
			if err != nil {
				t.Fatal(err)
			}
			for _, profile := range srv.NormalizedEnabledProfiles() {
				link, err := buildUserProfileLink(*srv, *user, profile, userLinkOptions{})
				if err != nil {
					t.Fatal(err)
				}
				lines = append(lines, user.UUID, link)
			}
		}
		bundle, _, err := f.app(st).renderDeployBundle(*srv, "", "")
		if err != nil {
			t.Fatal(err)
		}
		defer deploy.CleanupBundle(bundle)
		return strings.Join(append(lines, string(bundle.ConfigRaw)), "\n")
	}
	before := state()
	drive, password := t.TempDir(), passwordFile(t, copyPassword)
	f.mustRun("workspace", "export", drive, "--password-file", password)
	f.dir = filepath.Join(t.TempDir(), "workspace")
	f.mustRun("workspace", "import", copiesIn(t, drive)[0], "--password-file", password)
	if raw, err := os.ReadFile(filepath.Join(f.dir, "secret.key")); err != nil || strings.TrimSpace(string(raw)) != secret {
		t.Errorf("the secret key is not in the copy: %v", err)
	}
	f.mustRun("deploy", "main")
	wantNames(t, "main", f.serves("main"), "alice", "bob")
	if after := state(); after != before {
		t.Error("keys, links or the configuration changed")
	} else {
		t.Log("links are the same")
	}
}
