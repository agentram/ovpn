package workspacecopy

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/model"
	"xraykeeper/internal/observation"
	"xraykeeper/internal/sealedfile"
	"xraykeeper/internal/store/local"
	"xraykeeper/internal/testenv"
	"xraykeeper/internal/util"
)

func TestMain(m *testing.M) { os.Exit(testenv.Run(m)) }

var created = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// secret is a synthetic secret key.
var secret = strings.Repeat("0f", 32)

func put(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func databaseURL(dir string) string {
	address := util.FileURL(filepath.Join(dir, "xraykeeper.db"))
	return address.String()
}

func hostLine(t *testing.T, host string) string {
	t.Helper()
	key := filepath.Join(t.TempDir(), "host")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v %s", err, out)
	}
	fields := strings.Fields(read(t, key+".pub"))
	return host + " " + fields[0] + " " + fields[1]
}

// newWorkspace makes a workspace with four servers that keep their SSH keys in different places.
func newWorkspace(t *testing.T) (dir string, servers []model.Server) {
	t.Helper()
	ctx := context.Background()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir = filepath.Join(home, ".xraykeeper")
	store, err := local.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	put(t, filepath.Join(dir, "ssh", "id_ed25519"), "workspace key")
	put(t, filepath.Join(home, ".ssh", "id_ed25519"), "home key")
	put(t, filepath.Join(home, ".ssh", "id_ed25519.pub"), "home public key")
	userHosts := filepath.Join(home, ".ssh", "known_hosts")
	hashed := hostLine(t, "[192.0.2.2]:2222")
	put(t, userHosts, hashed+"\n"+hostLine(t, "192.0.2.3")+"\n")
	if out, err := exec.Command("ssh-keygen", "-H", "-f", userHosts).CombinedOutput(); err != nil {
		t.Fatalf("hash the host names: %v %s", err, out)
	}
	put(t, userHosts, read(t, userHosts)+hostLine(t, "private.example.test")+"\n")
	put(t, filepath.Join(dir, "known_hosts"), hostLine(t, "192.0.2.1")+"\n")
	for i, access := range []struct{ identity, hosts string }{
		{filepath.Join(dir, "ssh", "id_ed25519"), filepath.Join(dir, "known_hosts")},
		{"~/.ssh/id_ed25519", userHosts},
		{"", ""},
		{filepath.Join(home, ".ssh", "gone"), filepath.Join(dir, "known_hosts")},
	} {
		number := string(rune('1' + i))
		srv := &model.Server{Name: "s" + number, Host: "192.0.2." + number, Domain: "vpn.example.test", SSHUser: "root", SSHPort: 22,
			SSHIdentityFile: access.identity, SSHKnownHostsFile: access.hosts, SSHStrictHostKey: true, XrayVersion: "26.1.1",
			RealityPrivateKey: "a", RealityPublicKey: "b", RealityShortIDs: "ab", RealityServerName: "example.com", RealityTarget: "example.com:443", Enabled: true}
		if i == 1 {
			srv.SSHPort = 2222
		}
		if err := store.AddServer(ctx, srv); err != nil {
			t.Fatal(err)
		}
	}
	put(t, filepath.Join(dir, "secrets", "agent-token"), "token")
	put(t, filepath.Join(dir, "delivery", "bundles", "one.json"), "{}")
	put(t, filepath.Join(dir, "delivery", "push-pending"), "")
	if err := os.MkdirAll(filepath.Join(dir, "delivery", "invites"), 0o700); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(dir, "backups", "old.tgz"), "old")
	put(t, filepath.Join(dir, "operations", "journal.key"), "journal")
	put(t, filepath.Join(dir, "notes.txt"), "mine")
	history, err := observation.Open(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(history.Set(ctx, "fixture", "kept"), history.Close()); err != nil {
		t.Fatal(err)
	}
	servers, err = store.SSHAccess(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return dir, servers
}

func pack(t *testing.T, dir string, servers []model.Server, secretKey string, outsideKeys bool) ([]byte, []string) {
	t.Helper()
	job, err := Prepare(dir, servers, secretKey)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	leftOut, err := job.Write(context.Background(), &out, t.TempDir(), created, outsideKeys)
	if err != nil {
		t.Fatal(err)
	}
	return out.Bytes(), leftOut
}

func TestWorkspaceComesBackOnAnotherComputer(t *testing.T) {
	for _, outsideKeys := range []bool{true, false} {
		dir, servers := newWorkspace(t)
		packed, leftOut := pack(t, dir, servers, "", outsideKeys)
		if strings.Join(leftOut, ",") != "notes.txt" {
			t.Errorf("left out: %v", leftOut)
		}

		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		stage, target := t.TempDir(), filepath.Join(home, "keeper")
		restored, err := Restore(context.Background(), bytes.NewReader(packed), stage, target)
		if err != nil {
			t.Fatal(err)
		}
		store, err := local.Open(context.Background(), stage)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		now, err := store.SSHAccess(context.Background())
		if err != nil || len(now) != 4 {
			t.Fatalf("%d servers, %v", len(now), err)
		}
		want := []string{filepath.Join(target, "ssh", "id_ed25519"), filepath.Join(target, "ssh", "outside-id_ed25519"), "", filepath.Join(home, ".ssh", "gone")}
		missing := "s4"
		if !outsideKeys {
			want[1] = filepath.Join(home, ".ssh", "id_ed25519")
			missing = "s2 s4"
			if _, err := os.Stat(filepath.Join(stage, "ssh", "outside-id_ed25519")); err == nil {
				t.Error("a key outside the workspace was copied without a question")
			}
		} else if read(t, filepath.Join(stage, "ssh", "outside-id_ed25519")) != "home key" || read(t, filepath.Join(stage, "ssh", "outside-id_ed25519.pub")) != "home public key" {
			t.Error("the key from the home folder is not complete")
		}
		for i, srv := range now {
			if srv.SSHIdentityFile != want[i] || srv.SSHKnownHostsFile != filepath.Join(target, "known_hosts") {
				t.Errorf("%s: key %q, host keys %q", srv.Name, srv.SSHIdentityFile, srv.SSHKnownHostsFile)
			}
		}
		var names []string
		for _, srv := range now {
			if _, ok := restored.MissingKeys[srv.Name]; ok {
				names = append(names, srv.Name)
			}
		}
		if strings.Join(names, " ") != missing || strings.Join(restored.Agent, " ") != "s3" || strings.Join(restored.UnknownHosts, " ") != "s4" {
			t.Errorf("missing keys %v, agent %v, unknown hosts %v", names, restored.Agent, restored.UnknownHosts)
		}
		hosts := read(t, filepath.Join(stage, "known_hosts"))
		if strings.Contains(hosts, "private.example.test") || strings.Count(hosts, "\n") != 3 {
			t.Errorf("host keys of other computers were copied, or some are missing:\n%s", hosts)
		}
		if read(t, filepath.Join(stage, "secrets", "agent-token")) != "token" || read(t, filepath.Join(stage, "delivery", "bundles", "one.json")) != "{}" {
			t.Error("the content of a file changed")
		}
		if info, err := os.Stat(filepath.Join(stage, "delivery", "invites")); err != nil || !info.IsDir() {
			t.Error("an empty folder of subscriptions is gone, which stops publishing")
		}
		for _, name := range []string{"backups", "operations", "notes.txt", "delivery/push-pending"} {
			if _, err := os.Lstat(filepath.Join(stage, name)); err == nil {
				t.Errorf("%s was copied", name)
			}
		}
		history, err := observation.Open(stage, false)
		if err != nil || history.Setting(context.Background(), "fixture") != "kept" {
			t.Errorf("settings of checks: %v", err)
		} else {
			_ = history.Close()
		}
		if last, err := store.LastCopy(context.Background()); err != nil || !last.Equal(created) {
			t.Errorf("last copy %v, %v", last, err)
		}
		if runtime.GOOS != "windows" {
			_ = filepath.WalkDir(stage, func(path string, entry os.DirEntry, _ error) error {
				if info, err := entry.Info(); err == nil && info.Mode().Perm()&0o077 != 0 && path != stage {
					t.Errorf("%s has mode %v", path, info.Mode())
				}
				return nil
			})
		}
	}
}

// TestCopyOfARestoredWorkspace checks that keys from two moves do not take each other's name.
func TestCopyOfARestoredWorkspace(t *testing.T) {
	dir, _ := newWorkspace(t)
	put(t, filepath.Join(dir, "ssh", "outside-id_ed25519"), "key of the first move")
	store, err := local.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetSSHFiles(context.Background(), 1, filepath.Join(dir, "ssh", "outside-id_ed25519"), filepath.Join(dir, "known_hosts")); err != nil {
		t.Fatal(err)
	}
	servers, err := store.SSHAccess(context.Background())
	if err := errors.Join(err, store.Close()); err != nil {
		t.Fatal(err)
	}
	packed, _ := pack(t, dir, servers, "", true)
	stage := t.TempDir()
	restored, err := Restore(context.Background(), bytes.NewReader(packed), stage, stage)
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, restored.Access[0].SSHIdentityFile); got != "key of the first move" {
		t.Errorf("s1 has %q", got)
	}
	if got := read(t, restored.Access[1].SSHIdentityFile); got != "home key" {
		t.Errorf("s2 has %q", got)
	}
	// Releases before 2.2.0 would send the older users and subscriptions without a question.
	db, err := sql.Open("sqlite", databaseURL(stage))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var number int
	var release string
	if err := errors.Join(db.QueryRow(`PRAGMA user_version`).Scan(&number), db.QueryRow(`SELECT value FROM workspace_meta WHERE key='min_release'`).Scan(&release)); err != nil || number != 2 || release != "2.2.0" {
		t.Errorf("an older release can open the restored workspace: %d %q %v", number, release, err)
	}
}

func TestCopyIsConsistentWhileAnotherProgramWrites(t *testing.T) {
	dir, servers := newWorkspace(t)
	db, err := sql.Open("sqlite", databaseURL(dir)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	stop, done := make(chan struct{}), make(chan error, 1)
	go func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
			tx, err := db.Begin()
			if err == nil {
				for id := 1; id <= 4 && err == nil; id++ {
					_, err = tx.Exec(`UPDATE servers SET xray_version=? WHERE id=?`, i, id)
				}
				err = errors.Join(err, tx.Commit())
			}
			if err != nil {
				done <- err
				return
			}
		}
	}()
	for range 5 {
		packed, _ := pack(t, dir, servers, "", false)
		stage := t.TempDir()
		if _, err := Restore(context.Background(), bytes.NewReader(packed), stage, stage); err != nil {
			t.Fatal(err)
		}
		store, err := local.OpenReadOnly(context.Background(), stage)
		if err != nil {
			t.Fatal(err)
		}
		list, err := store.ListServers(context.Background())
		_ = store.Close()
		if err != nil {
			t.Fatal(err)
		}
		for _, srv := range list {
			if srv.XrayVersion != list[0].XrayVersion {
				t.Fatal("the copy has half of a change")
			}
		}
	}
	close(stop)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestEncryptedKeysNeedTheirSecretKey(t *testing.T) {
	dir, _ := newWorkspace(t)
	// The store reads the secret key once in a process, so the test encrypts a value itself.
	key, err := hex.DecodeString(secret)
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	box, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, box.NonceSize())
	value := "enc:v1:" + base64.RawStdEncoding.EncodeToString(box.Seal(nonce, nonce, []byte("private"), nil))
	db, err := sql.Open("sqlite", databaseURL(dir))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`UPDATE servers SET reality_private_key=? WHERE id=1`, value)
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	store, err := local.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CheckSecrets(context.Background(), secret); err != nil {
		t.Fatal(err)
	}
	if store.CheckSecrets(context.Background(), "") == nil || store.CheckSecrets(context.Background(), strings.Repeat("ab", 32)) == nil {
		t.Fatal("a missing or wrong secret key was accepted")
	}
	servers, err := store.SSHAccess(context.Background())
	if err := errors.Join(err, store.Close()); err != nil {
		t.Fatal(err)
	}
	packed, _ := pack(t, dir, servers, secret, false)
	stage := t.TempDir()
	if _, err := Restore(context.Background(), bytes.NewReader(packed), stage, stage); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(read(t, filepath.Join(stage, "secret.key"))) != secret {
		t.Error("the key from the variable is not in the copy")
	}
	without, _ := pack(t, dir, servers, "", false)
	if _, err := Restore(context.Background(), bytes.NewReader(without), t.TempDir(), stage); err == nil {
		t.Error("restored server keys that nobody can read")
	}
}

func TestCopyOfANewerProgramIsRefused(t *testing.T) {
	dir, servers := newWorkspace(t)
	db, err := sql.Open("sqlite", databaseURL(dir))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE workspace_meta SET value='9.8.7' WHERE key='min_release'; PRAGMA user_version = 99`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	packed, _ := pack(t, dir, servers, "", false)
	_, err = Restore(context.Background(), bytes.NewReader(packed), t.TempDir(), dir)
	var newer *local.NewerWorkspaceError
	if !errors.As(err, &newer) || newer.Release != "9.8.7" {
		t.Fatalf("got %v", err)
	}
}

func TestLinksInTheWorkspaceAreNotFollowed(t *testing.T) {
	dir, servers := newWorkspace(t)
	private := filepath.Join(t.TempDir(), "private")
	put(t, private, "private")
	if err := os.Symlink(private, filepath.Join(dir, "secrets", "link")); err != nil {
		t.Skip(err)
	}
	packed, leftOut := pack(t, dir, servers, "", false)
	if strings.Join(leftOut, ",") != "notes.txt,secrets/link" && strings.Join(leftOut, ",") != "secrets/link,notes.txt" {
		t.Errorf("left out: %v", leftOut)
	}
	stage := t.TempDir()
	if _, err := Restore(context.Background(), bytes.NewReader(packed), stage, stage); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(stage, "secrets", "link")); err == nil {
		t.Error("the target of a link was copied")
	}
}

type entry struct {
	header  tar.Header
	content string
}

func archive(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var out bytes.Buffer
	zipped := gzip.NewWriter(&out)
	w := tar.NewWriter(zipped)
	for _, e := range entries {
		header := e.header
		header.Size = int64(len(e.content))
		if err := w.WriteHeader(&header); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, e.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(w.Close(), zipped.Close()); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// TestHostileContentIsRefused covers files made by somebody who knows the password.
func TestHostileContentIsRefused(t *testing.T) {
	dir, servers := newWorkspace(t)
	database := read(t, filepath.Join(dir, "xraykeeper.db"))
	list := func(keys ...Key) entry {
		raw, err := json.Marshal(Manifest{Created: created, Servers: keys})
		if err != nil {
			t.Fatal(err)
		}
		return entry{tar.Header{Name: "manifest.json"}, string(raw)}
	}
	file := func(name string) entry { return entry{tar.Header{Name: name}, "x"} }
	all := make([]Key, len(servers))
	for i, srv := range servers {
		all[i] = Key{ServerID: srv.ID}
	}
	stolen := append([]Key(nil), all...)
	stolen[0].File = "ssh/../../../etc/key"
	absent := append([]Key(nil), all...)
	absent[0].File = "ssh/id"
	good := entry{tar.Header{Name: "xraykeeper.db"}, database}
	cases := map[string][]entry{
		"no list":             {good},
		"list is not first":   {good, list(all...)},
		"no database":         {list(all...)},
		"parent folder":       {list(all...), good, file("../outside")},
		"parent in a folder":  {list(all...), good, file("ssh/../../outside")},
		"full path":           {list(all...), good, file("/outside")},
		"Windows path":        {list(all...), good, file(`ssh/..\..\outside`)},
		"Windows drive":       {list(all...), good, file("ssh/C:outside")},
		"unknown file":        {list(all...), good, file("run.sh")},
		"unknown folder":      {list(all...), good, file("backups/x.tgz")},
		"deep folder":         {list(all...), good, file("ssh/a/b")},
		"a folder of keys":    {list(all...), good, {tar.Header{Name: "ssh/x", Typeflag: tar.TypeDir}, ""}},
		"twice":               {list(all...), good, file("ssh/id"), file("ssh/id")},
		"differ in case only": {list(all...), good, file("ssh/id"), file("ssh/ID")},
		"link":                {list(all...), good, {tar.Header{Name: "ssh/id", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}, ""}},
		"hard link":           {list(all...), good, {tar.Header{Name: "ssh/id", Typeflag: tar.TypeLink, Linkname: "xraykeeper.db"}, ""}},
		"key outside":         {list(stolen...), good},
		"key is not there":    {list(absent...), good},
		"server not in list":  {list(all[1:]...), good},
		"waiting push":        {list(all...), good, file("delivery/push-pending")},
		"control characters":  {list(append([]Key{{ServerID: servers[0].ID, Path: "~/\x1b[2J"}}, all[1:]...)...), good},
	}
	for name, entries := range cases {
		parent := t.TempDir()
		stage := filepath.Join(parent, "one", "stage")
		if err := os.MkdirAll(stage, 0o700); err != nil {
			t.Fatal(err)
		}
		_, err := Restore(context.Background(), bytes.NewReader(archive(t, entries...)), stage, stage)
		if !errors.Is(err, sealedfile.ErrDamaged) {
			t.Errorf("%s: %v", name, err)
		}
		if found, _ := filepath.Glob(filepath.Join(parent, "*", "outside")); len(found) > 0 {
			t.Errorf("%s: wrote %v", name, found)
		}
		if _, err := os.Lstat(filepath.Join(parent, "outside")); err == nil {
			t.Errorf("%s: wrote outside its folder", name)
		}
	}
	stage := t.TempDir()
	if _, err := Restore(context.Background(), bytes.NewReader(archive(t, list(all...), good)), stage, stage); err != nil {
		t.Errorf("the good archive of this test: %v", err)
	}
	whole := archive(t, list(all...), good, file("ssh/id"))
	for _, cut := range []int{len(whole) / 2, len(whole) - 1} {
		if _, err := Restore(context.Background(), bytes.NewReader(whole[:cut]), t.TempDir(), stage); !errors.Is(err, sealedfile.ErrDamaged) {
			t.Errorf("cut at %d: %v", cut, err)
		}
	}
}

func TestHostileSSHAccessIsRefused(t *testing.T) {
	for name, change := range map[string]string{
		"option as a host":    `UPDATE servers SET host='-oProxyCommand=x' WHERE id=1`,
		"option as a user":    `UPDATE servers SET ssh_user='-oProxyCommand=x' WHERE id=1`,
		"space in a host":     `UPDATE servers SET host='192.0.2.1 x' WHERE id=1`,
		"escape in a host":    `UPDATE servers SET host='192.0.2.1' || char(27) WHERE id=1`,
		"line feed in a user": `UPDATE servers SET ssh_user='root' || char(10) || 'x' WHERE id=1`,
		"escape in a name":    `UPDATE servers SET name='s1' || char(27) WHERE id=1`,
	} {
		dir, servers := newWorkspace(t)
		db, err := sql.Open("sqlite", databaseURL(dir))
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec(change)
		if err := errors.Join(err, db.Close()); err != nil {
			t.Fatal(err)
		}
		packed, _ := pack(t, dir, servers, "", false)
		if _, err := Restore(context.Background(), bytes.NewReader(packed), t.TempDir(), dir); !errors.Is(err, sealedfile.ErrDamaged) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestLinkedFoldersDoNotHideWhereAKeyIs opens the workspace through a link, and keeps a link to a
// key of the home folder in the workspace.
func TestLinkedFoldersDoNotHideWhereAKeyIs(t *testing.T) {
	dir, servers := newWorkspace(t)
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Skip(err)
	}
	if err := os.Symlink(filepath.Join(util.HomeDir(), ".ssh", "id_ed25519"), filepath.Join(dir, "ssh", "linked")); err != nil {
		t.Fatal(err)
	}
	servers[2].SSHIdentityFile = filepath.Join(dir, "ssh", "linked")
	for _, place := range []string{dir, alias} {
		job, err := Prepare(place, servers, "")
		if err != nil {
			t.Fatal(err)
		}
		keys := job.OutsideKeys()
		if len(keys) != 1 || strings.Join(keys[0].Servers, " ") != "s2 s3" {
			t.Errorf("outside of %s: %+v", place, keys)
		}
		if got := job.plan.keys[0].File; got != "ssh/id_ed25519" {
			t.Errorf("the key of the workspace is %q", got)
		}
	}
}

func TestVerifyFindsAnotherAccess(t *testing.T) {
	dir, servers := newWorkspace(t)
	packed, _ := pack(t, dir, servers, "", true)
	stage := t.TempDir()
	restored, err := Restore(context.Background(), bytes.NewReader(packed), stage, dir)
	if err != nil {
		t.Fatal(err)
	}
	check := func(servers []model.Server) error {
		job, err := Prepare(dir, servers, "")
		if err != nil {
			t.Fatal(err)
		}
		return job.Verify(restored, stage, true)
	}
	if err := check(servers); err != nil {
		t.Errorf("an equal copy: %v", err)
	}
	moved := append([]model.Server(nil), servers...)
	moved[0].Host = "192.0.2.9"
	if check(moved) == nil || check(servers[:3]) == nil {
		t.Error("another address or a missing server was not found")
	}
	put(t, filepath.Join(util.HomeDir(), ".ssh", "id_ed25519"), "a new key")
	if check(servers) == nil {
		t.Error("another key was not found")
	}
}
