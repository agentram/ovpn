package cli

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"xraykeeper/internal/doctor"
	"xraykeeper/internal/model"
	"xraykeeper/internal/observation"
	"xraykeeper/internal/operations"
	"xraykeeper/internal/sealedfile"
	"xraykeeper/internal/store/local"
	"xraykeeper/internal/util"
	"xraykeeper/internal/workspacecopy"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

const (
	copyExtension = ".xkcopy"
	copyTime      = "20060102T150405Z"
	// minCopyPassword is long because a copy can be tried offline by whoever gets it.
	minCopyPassword = 12
	maxCopyPassword = 1024
	// copyDueAfter is the age at which doctor asks for a new copy.
	copyDueAfter = 30 * 24 * time.Hour
	// firstCopyAfter leaves time for the first copy of a new workspace.
	firstCopyAfter = 7 * 24 * time.Hour
)

var copyNames = regexp.MustCompile(`^xraykeeper-([0-9a-f]{8})-[0-9]{8}T[0-9]{6}Z\.xkcopy$`)

// Tests make these cheaper and shorter.
var (
	copyCosts      = sealedfile.DefaultParams
	copyLockWait   = time.Minute
	copyLockPeriod = 200 * time.Millisecond
)

// workspaceCopy exports and imports the workspace.
type workspaceCopy struct {
	*App
	answers      *bufio.Reader // nil when nobody can answer
	readPassword func() (string, error)
	passwordFile string
	withKeys     bool
	keysDecided  bool
	keep         int
	replace      bool
}

func (a *App) workspaceCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "workspace", Short: "Copy the workspace of this computer to one encrypted file, and restore it"}
	cmd.AddCommand(a.workspaceExportCmd(), a.workspaceImportCmd())
	return cmd
}

func (a *App) newWorkspaceCopy(cmd *cobra.Command) *workspaceCopy {
	a.ctx = cmd.Context()
	c := &workspaceCopy{App: a, readPassword: readTerminalPassword}
	if term.IsTerminal(int(os.Stdin.Fd())) {
		c.answers = bufio.NewReader(os.Stdin)
	}
	return c
}

func (a *App) workspaceExportCmd() *cobra.Command {
	var options workspaceCopy
	cmd := &cobra.Command{
		Use:   "export <folder or file>",
		Short: "Write servers, users and keys to one file protected by a password",
		Long: `Write servers, users and keys to one file protected by a password.

In a folder the file gets a name with the date. Without --password-file the command asks for the
password. With it the command asks nothing, so it can run on a schedule.`,
		Example: "  xraykeeper workspace export /Volumes/usb\n  xraykeeper workspace export ~/Backups --password-file ~/.config/xraykeeper-copy-password --keep 14",
		Args:    cobra.ExactArgs(1),
		// It must not create a workspace where there is none.
		Annotations: map[string]string{"xraykeeper.local-state": "none"},
		RunE: func(cmd *cobra.Command, args []string) error {
			if a.dryRun {
				return errors.New("workspace export has no --dry-run preview; it changes nothing but the new file")
			}
			c := a.newWorkspaceCopy(cmd)
			c.passwordFile, c.keep, c.withKeys = options.passwordFile, options.keep, options.withKeys
			c.keysDecided = cmd.Flags().Changed("with-ssh-keys")
			return c.export(cmd.InOrStdin(), args[0])
		},
	}
	cmd.Flags().StringVar(&options.passwordFile, "password-file", "", "Read the password from this file, or from the standard input with -")
	cmd.Flags().BoolVar(&options.withKeys, "with-ssh-keys", false, "Include the SSH keys that are outside the workspace, such as ~/.ssh/id_ed25519 (default: ask, or no)")
	cmd.Flags().IntVar(&options.keep, "keep", 0, "Keep only this many copies of this workspace in the folder (default: all)")
	return cmd
}

func (a *App) workspaceImportCmd() *cobra.Command {
	var options workspaceCopy
	cmd := &cobra.Command{
		Use:   "import <file>",
		Short: "Restore the workspace from a file made by workspace export",
		Long: `Restore the workspace from a file made by workspace export.

Nothing is changed before the whole file is checked. With --dry-run the file is only checked.`,
		Example:     "  xraykeeper workspace import /Volumes/usb/xraykeeper-1a2b3c4d-20260102T030405Z.xkcopy",
		Args:        cobra.ExactArgs(1),
		Annotations: map[string]string{"xraykeeper.local-state": "none"},
		RunE: func(cmd *cobra.Command, args []string) error {
			c := a.newWorkspaceCopy(cmd)
			c.passwordFile, c.replace = options.passwordFile, options.replace
			return c.restore(cmd.InOrStdin(), args[0])
		},
	}
	cmd.Flags().StringVar(&options.passwordFile, "password-file", "", "Read the password from this file, or from the standard input with -")
	cmd.Flags().BoolVar(&options.replace, "replace", false, "Put the copy in the place of an existing workspace, which is kept under another name")
	return cmd
}

func (c *workspaceCopy) say(format string, args ...any) {
	fmt.Fprintf(c.output(), format+"\n", args...)
}

// interruptible lets the deferred cleanup run when the command is interrupted. It starts after the
// last question, because a waiting question would not notice it.
func (c *workspaceCopy) interruptible() (context.Context, func()) {
	ctx, stop := signal.NotifyContext(c.ctx, stopSignals()...)
	// The handler of a dry run ends the process at once, in the middle of the cleanup.
	c.stopSignalCleanup()
	return ctx, stop
}

// prepareExport reads what a copy needs from the workspace as it is now.
func (c *workspaceCopy) prepareExport(store *local.Store, dataDir string) (*workspacecopy.Export, error) {
	servers, err := store.SSHAccess(c.ctx)
	if err != nil {
		return nil, err
	}
	secretKey, _, err := local.SecretKey()
	if err != nil {
		return nil, err
	}
	if err := store.CheckSecrets(c.ctx, secretKey); err != nil {
		return nil, fmt.Errorf("%w, so a copy would be useless. Set XRAYKEEPER_SECRET_KEY or %s to the right key first", err, filepath.Join(util.DefaultDataDir(), "secret.key"))
	}
	return workspacecopy.Prepare(dataDir, servers, secretKey)
}

func (c *workspaceCopy) export(stdin io.Reader, destination string) error {
	if c.keep < 0 {
		return errors.New("--keep must be a positive number")
	}
	dataDir, err := filepath.Abs(c.dataDir)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dataDir, "xraykeeper.db")); err != nil {
		return fmt.Errorf("no workspace in %s: %w", dataDir, err)
	}
	store, err := local.Open(c.ctx, dataDir)
	if err != nil {
		return err
	}
	defer store.Close()
	created := util.NowUTC().Truncate(time.Second)
	id, target, err := c.exportTarget(store, dataDir, destination, created)
	if err != nil {
		return err
	}
	job, err := c.prepareExport(store, dataDir)
	if err != nil {
		return err
	}
	if err := c.decideKeys(job); err != nil {
		return err
	}
	password, err := c.newPassword(stdin)
	if err != nil {
		return err
	}

	ctx, stop := c.interruptible()
	defer stop()
	partial, err := os.CreateTemp(filepath.Dir(target), ".xraykeeper-copy-*.partial")
	if err != nil {
		return fmt.Errorf("write to %s: %w", filepath.Dir(target), err)
	}
	defer os.Remove(partial.Name())
	defer partial.Close()
	var leftOut []string
	var restored *workspacecopy.Restored
	var size int64
	err = withWaitingWriter(ctx, dataDir, func() error {
		// The questions and the wait took time.
		asked := job
		if job, err = c.prepareExport(store, dataDir); err != nil {
			return err
		}
		if !job.SameOutsideKeys(asked) {
			return &detailedError{code: "STALE_PLAN", detail: errors.New("the SSH keys of the servers changed meanwhile, so no copy was made")}
		}
		stage, err := job.NewStage()
		if err != nil {
			return err
		}
		defer os.RemoveAll(stage)
		sealed, err := sealedfile.NewWriter(partial, password, copyCosts)
		if err != nil {
			return err
		}
		if leftOut, err = job.Write(ctx, sealed, stage, created, c.withKeys); err != nil {
			return err
		}
		if err := sealed.Close(); err != nil {
			return err
		}
		if err := partial.Sync(); err != nil && !errors.Is(err, errors.ErrUnsupported) {
			return err
		}
		if err := partial.Close(); err != nil {
			return err
		}
		// A copy that cannot be restored is worse than an error now.
		if restored, size, err = c.tryCopy(ctx, partial.Name(), password, dataDir, stage, job); err != nil {
			return fmt.Errorf("the new copy could not be read back and was removed: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if _, err := os.Lstat(target); err == nil {
		return fmt.Errorf("%s exists already", target)
	}
	if err := os.Rename(partial.Name(), target); err != nil {
		return err
	}
	if err := store.SetLastCopy(ctx, created); err != nil {
		c.say("Warning: the time of this copy was not saved, so doctor will not know it: %v", err)
	}
	if c.keep > 0 {
		if err := pruneCopies(target, id, c.keep); err != nil {
			c.say("Warning: old copies were not removed: %v", err)
		}
	}
	c.reportExport(job, restored, target, size, leftOut)
	return nil
}

// exportTarget returns the path of the new file and the short name of the workspace.
func (c *workspaceCopy) exportTarget(store *local.Store, dataDir, destination string, created time.Time) (id, target string, err error) {
	if target, err = filepath.Abs(destination); err != nil {
		return "", "", err
	}
	info, err := os.Stat(target)
	switch {
	case err == nil && info.IsDir():
		var random [4]byte
		if _, err := rand.Read(random[:]); err != nil {
			return "", "", err
		}
		if id, err = store.CopyID(c.ctx, hex.EncodeToString(random[:])); err != nil {
			return "", "", err
		}
		target = filepath.Join(target, "xraykeeper-"+id+"-"+created.Format(copyTime)+copyExtension)
	case err == nil:
		return "", "", fmt.Errorf("%s exists already; give a folder or a new name", target)
	case !errors.Is(err, fs.ErrNotExist):
		return "", "", err
	case !strings.HasSuffix(target, copyExtension):
		// Also a drive that is not connected: nothing must be written to the place where it belongs.
		return "", "", fmt.Errorf("there is no folder %s: connect the drive or create the folder. The name of a file must end with %s", target, copyExtension)
	case c.keep > 0:
		return "", "", errors.New("--keep needs a folder, not the name of a file")
	}
	folder, err := filepath.EvalSymlinks(filepath.Dir(target))
	if err != nil {
		return "", "", err
	}
	workspace, err := filepath.EvalSymlinks(dataDir)
	if err != nil {
		return "", "", err
	}
	if rel, err := filepath.Rel(workspace, folder); err == nil && filepath.IsLocal(rel) {
		return "", "", errors.New("the copy must be outside the workspace, better on another drive or computer")
	}
	return id, target, nil
}

// decideKeys asks whether SSH keys from other folders go into the copy.
func (c *workspaceCopy) decideKeys(job *workspacecopy.Export) error {
	keys := job.OutsideKeys()
	if c.keysDecided || len(keys) == 0 || c.answers == nil || c.passwordFile != "" {
		return nil
	}
	c.say("These SSH keys open your servers and are outside the workspace:")
	for _, key := range keys {
		c.say("  %s (%s)", key.Path, strings.Join(key.Servers, ", "))
	}
	fmt.Fprint(c.output(), "Include them? Without them you need your own copy of each key. [yes/no]: ")
	for {
		line, err := c.answers.ReadString('\n')
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
			c.withKeys = true
			return nil
		case "n", "no":
			return nil
		}
		if err != nil {
			return errors.New("stopped; no copy was made")
		}
		fmt.Fprint(c.output(), "yes or no: ")
	}
}

func (c *workspaceCopy) newPassword(stdin io.Reader) ([]byte, error) {
	check := func(password []byte) error {
		if len([]rune(string(password))) < minCopyPassword {
			return fmt.Errorf("the password needs at least %d characters; several random words are good", minCopyPassword)
		}
		return nil
	}
	if c.passwordFile != "" {
		password, err := c.filePassword(stdin)
		if err != nil {
			return nil, err
		}
		return password, check(password)
	}
	for {
		password, err := c.askPassword("New password for the file, at least 12 characters (not shown): ")
		if err != nil {
			return nil, err
		}
		if err := check(password); err != nil {
			c.say("  %v.", err)
			continue
		}
		again, err := c.askPassword("The same password again: ")
		if err != nil {
			return nil, err
		}
		if string(again) == string(password) {
			return password, nil
		}
		c.say("  The two passwords differ.")
	}
}

func (c *workspaceCopy) askPassword(question string) ([]byte, error) {
	if c.answers == nil {
		return nil, errors.New("add --password-file: nobody can type a password here, because this is not a terminal")
	}
	fmt.Fprint(c.output(), question)
	password, err := c.readPassword()
	c.say("")
	if err != nil || password == "" {
		return nil, errors.New("stopped: no password was typed")
	}
	return []byte(password), nil
}

// filePassword reads the password for a run without a person.
func (c *workspaceCopy) filePassword(stdin io.Reader) ([]byte, error) {
	in := stdin
	if c.passwordFile != "-" {
		file, err := os.Open(c.passwordFile)
		if err != nil {
			return nil, fmt.Errorf("read the password: %w", err)
		}
		defer file.Close()
		if info, err := file.Stat(); err == nil && runtime.GOOS != "windows" && info.Mode().IsRegular() && info.Mode().Perm()&0o077 != 0 {
			fmt.Fprintf(os.Stderr, "Warning: other accounts of this computer can read %s; run `chmod 600` on it.\n", c.passwordFile)
		}
		in = file
	}
	raw, err := io.ReadAll(io.LimitReader(in, maxCopyPassword+1))
	if err != nil {
		return nil, fmt.Errorf("read the password: %w", err)
	}
	password := strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r")
	if password == "" || len(raw) > maxCopyPassword || strings.ContainsAny(password, "\r\n") {
		return nil, errors.New("the password file must have one line with the password")
	}
	return []byte(password), nil
}

// withWaitingWriter runs fn while no other command changes the workspace.
func withWaitingWriter(ctx context.Context, dataDir string, fn func() error) error {
	for deadline := time.Now().Add(copyLockWait); ; {
		started := false
		err := operations.WithWriter(dataDir, func() error {
			started = true
			return fn()
		})
		if started || !errors.Is(err, operations.ErrBusy) || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(copyLockPeriod):
		}
	}
}

// tryCopy restores a new copy into the folder stage and compares it with the workspace.
func (c *workspaceCopy) tryCopy(ctx context.Context, path string, password []byte, target, stage string, job *workspacecopy.Export) (*workspacecopy.Restored, int64, error) {
	file, header, err := openCopy(path)
	if err != nil {
		return nil, 0, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, 0, err
	}
	content, err := header.Open(file, password)
	if err != nil {
		return nil, 0, err
	}
	dir := filepath.Join(stage, "restored")
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, 0, err
	}
	restored, err := workspacecopy.Restore(ctx, content, dir, target)
	if err != nil {
		return nil, 0, err
	}
	return restored, info.Size(), job.Verify(restored, dir, c.withKeys)
}

func openCopy(path string) (*os.File, *sealedfile.Header, error) {
	file, err := os.Open(path) // #nosec G304 -- the file that the operator named.
	if err != nil {
		return nil, nil, err
	}
	header, err := sealedfile.ReadHeader(file)
	if err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	return file, header, nil
}

// pruneCopies removes the oldest copies of one workspace. The new copy always stays. Copies with a
// later date come from a time when the clock was wrong, so they go first.
func pruneCopies(latest, id string, keep int) error {
	folder := filepath.Dir(latest)
	entries, err := os.ReadDir(folder)
	if err != nil {
		return err
	}
	var older []string
	for _, entry := range entries {
		match := copyNames.FindStringSubmatch(entry.Name())
		if match != nil && match[1] == id && entry.Type().IsRegular() && entry.Name() != filepath.Base(latest) {
			older = append(older, entry.Name())
		}
	}
	slices.SortFunc(older, func(a, b string) int {
		if later := a > filepath.Base(latest); later != (b > filepath.Base(latest)) {
			if later {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	for len(older) > keep-1 {
		if err := os.Remove(filepath.Join(folder, older[0])); err != nil {
			return err
		}
		older = older[1:]
	}
	return nil
}

func (c *workspaceCopy) reportExport(job *workspacecopy.Export, restored *workspacecopy.Restored, target string, size int64, leftOut []string) {
	c.say("Saved %s and %s to %s (%s). The file was read back and checked.", counted(len(restored.Access), "server"), counted(restored.Users, "user"), target, formatTrafficBytes(size))
	var missing []string
	if keys := job.OutsideKeys(); len(keys) > 0 {
		if c.withKeys {
			c.say("SSH keys in the file: %s.", keyList(keys))
		} else {
			missing = append(missing, "SSH keys outside the workspace: "+keyList(keys)+". Keep your own copy of them, or add --with-ssh-keys")
		}
	}
	if keys := job.MissingKeys(); len(keys) > 0 {
		missing = append(missing, "SSH keys that are saved for a server but do not exist: "+keyList(keys))
	}
	if servers := job.AgentServers(); len(servers) > 0 {
		missing = append(missing, "the keys of your SSH agent, which open "+strings.Join(servers, ", "))
	}
	var settings []string
	for _, variable := range os.Environ() {
		if name, _, _ := strings.Cut(variable, "="); strings.HasPrefix(name, "XRAYKEEPER_") && name != "XRAYKEEPER_SECRET_KEY" {
			settings = append(settings, name)
		}
	}
	if len(settings) > 0 {
		slices.Sort(settings)
		missing = append(missing, "the values of these variables: "+strings.Join(settings, ", "))
	}
	if len(leftOut) > 0 {
		missing = append(missing, "other files and links in the workspace: "+strings.Join(leftOut, ", "))
	}
	if strings.TrimSpace(os.Getenv("XRAYKEEPER_SECRET_KEY")) != "" {
		c.say("The key from XRAYKEEPER_SECRET_KEY is in the file; after an import it is in secret.key.")
	}
	missing = append(missing, "~/.ssh/config, local backups, the list of past operations and downloaded tools")
	c.say("Not in the file:")
	for _, line := range missing {
		c.say("  - %s", line)
	}
	c.say("Keep the password in a password manager: nobody can open the file without it.")
}

func keyList(keys []workspacecopy.OutsideKey) string {
	list := make([]string, len(keys))
	for i, key := range keys {
		list[i] = fmt.Sprintf("%s (%s)", key.Path, strings.Join(key.Servers, ", "))
	}
	return strings.Join(list, ", ")
}

func counted(n int, noun string) string {
	if n != 1 {
		noun += "s"
	}
	return fmt.Sprintf("%d %s", n, noun)
}

func (c *workspaceCopy) restore(stdin io.Reader, path string) error {
	target, err := filepath.Abs(c.dataDir)
	if err != nil {
		return err
	}
	place, _, err := c.importPlace(target)
	if err != nil {
		return err
	}
	file, header, err := openCopy(path)
	if err != nil {
		return err
	}
	defer file.Close()
	content, err := c.unlock(stdin, file, header)
	if err != nil {
		return err
	}

	ctx, stop := c.interruptible()
	defer stop()
	parent := filepath.Dir(place)
	if c.dryRun {
		parent = ""
	} else if err := os.MkdirAll(parent, 0o755); err != nil { // #nosec G301 -- a parent folder, as for a new workspace.
		return err
	}
	if !c.dryRun {
		removeStaleStages(place)
	}
	// Next to its place, so that the last step is one rename.
	stage, err := os.MkdirTemp(parent, filepath.Base(place)+"-import-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	restored, err := workspacecopy.Restore(ctx, content, stage, target)
	if err != nil {
		return fmt.Errorf("nothing was restored: %w", err)
	}
	if c.dryRun {
		c.say("The file is complete and the password opens it: %s and %s, saved %s.", counted(len(restored.Access), "server"), counted(restored.Users, "user"), copyAge(restored.Created))
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Typing the password and unpacking take time, and another program may have started since.
	place, occupied, err := c.importPlace(target)
	if err != nil {
		return fmt.Errorf("nothing was restored: %w", err)
	}
	kept, err := swapWorkspace(stage, place, occupied)
	if err != nil {
		return err
	}
	c.reportImport(restored, target, kept)
	return nil
}

// removeStaleStages removes what an interrupted import left next to the workspace a day ago or
// earlier: it holds keys. A workspace that an import put aside has another name and stays.
func removeStaleStages(place string) {
	name := regexp.MustCompile(`^` + regexp.QuoteMeta(filepath.Base(place)) + `-import-[0-9]+$`)
	entries, err := os.ReadDir(filepath.Dir(place))
	if err != nil {
		return
	}
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || !entry.IsDir() || !name.MatchString(entry.Name()) || time.Since(info.ModTime()) < 24*time.Hour {
			continue
		}
		path := filepath.Join(filepath.Dir(place), entry.Name())
		if inside, err := os.ReadDir(path); err == nil && !slices.ContainsFunc(inside, func(file fs.DirEntry) bool { return !ownName(file.Name()) }) {
			_ = os.RemoveAll(path)
		}
	}
}

// ownName reports a file or folder that XrayKeeper makes in a workspace.
func ownName(name string) bool {
	return workspacecopy.OwnName(name) || strings.HasPrefix(name, "xraykeeper.db-")
}

// importPlace returns the real folder of the workspace and whether something is there. A folder
// without a database, as Desk makes it at its first start, is no workspace that could be lost.
func (c *workspaceCopy) importPlace(target string) (place string, occupied bool, err error) {
	if _, err := os.Lstat(target); errors.Is(err, fs.ErrNotExist) {
		return target, false, nil
	}
	if place, err = filepath.EvalSymlinks(target); err != nil {
		return "", false, err
	}
	entries, err := os.ReadDir(place)
	if err != nil || len(entries) == 0 {
		return place, false, err
	}
	if c.dryRun {
		return place, true, nil
	}
	info, err := os.Stat(place)
	if err != nil {
		return "", false, err
	}
	_, noDatabase := os.Lstat(filepath.Join(place, "xraykeeper.db"))
	fresh := errors.Is(noDatabase, fs.ErrNotExist) && !slices.ContainsFunc(entries, func(entry fs.DirEntry) bool { return !workspacecopy.OwnName(entry.Name()) })
	if noDatabase != nil && !fresh || local.SharedDirectory(info) {
		return "", false, fmt.Errorf("%s has other files; choose a new folder with --data-dir", place)
	}
	if !c.replace && !fresh {
		return "", false, fmt.Errorf("there is a workspace in %s already. Add --replace to put the copy in its place; the present one is then kept under another name", place)
	}
	unlock, err := observation.Lock(place)
	if err == nil {
		unlock()
		err = operations.CheckDetached(place)
	}
	if err != nil {
		return "", false, &detailedError{code: operations.ErrBusy.Error(), detail: errors.New("XrayKeeper Desk or `xraykeeper observe run` works with this workspace; quit it first")}
	}
	return place, true, operations.WithWriter(place, func() error { return nil })
}

// unlock opens the content with the password. A person can try three times.
func (c *workspaceCopy) unlock(stdin io.Reader, file *os.File, header *sealedfile.Header) (io.Reader, error) {
	start, err := file.Seek(0, io.SeekCurrent)
	if err != nil {
		return nil, err
	}
	for attempt := 1; ; attempt++ {
		var password []byte
		if c.passwordFile != "" {
			password, err = c.filePassword(stdin)
		} else {
			password, err = c.askPassword("Password of the file (not shown): ")
		}
		if err != nil {
			return nil, err
		}
		content, err := header.Open(file, password)
		if !errors.Is(err, sealedfile.ErrPassword) || c.passwordFile != "" || attempt == 3 {
			return content, err
		}
		c.say("  This password does not open the file.")
		if _, err := file.Seek(start, io.SeekStart); err != nil {
			return nil, err
		}
	}
}

// swapWorkspace puts stage in its place and returns where the previous workspace is now.
func swapWorkspace(stage, place string, occupied bool) (kept string, err error) {
	if occupied {
		kept = place + "-before-import-" + util.NowUTC().Format(copyTime)
		if err := os.Rename(place, kept); err != nil {
			return "", fmt.Errorf("the present workspace could not be renamed, nothing was changed: %w", err)
		}
	} else if err := os.Remove(place); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("nothing was restored: %w", err)
	}
	if err := os.Rename(stage, place); err != nil {
		if kept != "" {
			if back := os.Rename(kept, place); back != nil {
				return "", fmt.Errorf("nothing was restored, and the previous workspace is in %s: rename it to %s: %w", kept, place, errors.Join(err, back))
			}
		}
		return "", fmt.Errorf("nothing was restored: %w", err)
	}
	return kept, nil
}

func (c *workspaceCopy) reportImport(restored *workspacecopy.Restored, target, kept string) {
	program := "xraykeeper"
	if target != util.DefaultDataDir() {
		program += " --data-dir " + quoted(target)
	}
	c.say("Restored %s and %s to %s.", counted(len(restored.Access), "server"), counted(restored.Users, "user"), target)
	if kept != "" {
		if _, err := os.Stat(filepath.Join(kept, "xraykeeper.db")); err == nil {
			c.say("The previous workspace is now %s. Delete it when you do not need it: it holds keys.", kept)
		} else {
			c.say("The folder was there without servers and users. Its files are now in %s.", kept)
		}
	}
	var todo []string
	if err := c.checkActiveKey(target); err != nil {
		todo = append(todo, err.Error())
	}
	for _, srv := range restored.Access {
		name := quoted(srv.Name)
		if path, missing := restored.MissingKeys[srv.Name]; missing {
			todo = append(todo, fmt.Sprintf("%s: its SSH key is not here. Copy it to %s, or run `%s server set-ssh %s --ssh-identity <key>`", srv.Name, quoted(path), program, name))
		}
		if slices.Contains(restored.Agent, srv.Name) {
			todo = append(todo, fmt.Sprintf("%s: it was opened with a key of the SSH agent. Add this key to the agent here", srv.Name))
		}
		if slices.Contains(restored.UnknownHosts, srv.Name) {
			todo = append(todo, fmt.Sprintf("%s: its host key was not saved. Run `%s server inspect --host %s`, compare the fingerprint, then `%s server set-ssh %s --trust-fingerprint SHA256:...`", srv.Name, program, quoted(srv.Host), program, name))
		}
		if srv.Role == model.ServerRoleProxy {
			todo = append(todo, fmt.Sprintf("%s: run `%s config validate --server %s` once to download its routing lists", srv.Name, program, name))
		}
	}
	if len(todo) > 0 {
		c.say("\nTo do before you manage the servers:")
		for _, line := range todo {
			c.say("  - %s.", line)
		}
	}
	c.say("\nThen check each server: `%s doctor <server>`.", program)
	c.say("\nWarning: the copy was saved %s. Later changes are not in it, and a deploy from here undoes them on the servers: people added later lose access, and people whom you removed or disabled later get access again. Compare `%s user list` with who should have access before the first deploy.", copyAge(restored.Created), program)
	if len(restored.HeldDelivery) > 0 {
		c.say("Subscriptions are not sent to %s yet, because the ones there may be newer. When the list of users is right, run `%s subscription sync` or deploy %s.", strings.Join(restored.HeldDelivery, ", "), program, strings.Join(restored.HeldDelivery, ", "))
	}
	c.say("Warning: change servers and users from one computer only. Two copies of a workspace do not know about each other, and each deploy undoes the changes of the other one. Quit XrayKeeper Desk on the old computer, because it also sends subscriptions by itself, and delete the workspace there.")
}

var plainValue = regexp.MustCompile(`^[A-Za-z0-9_./:@-]+$`)

// quoted returns a value as a shell needs it. Usual names stay as they are.
func quoted(value string) string {
	if plainValue.MatchString(value) {
		return value
	}
	return shellQuote(value)
}

// checkActiveKey reports when the commands here use another secret key than the restored one.
func (c *workspaceCopy) checkActiveKey(target string) error {
	store, err := local.OpenReadOnly(c.ctx, target)
	if err != nil {
		return err
	}
	defer store.Close()
	secretKey, found, err := local.SecretKey()
	if err != nil {
		return err
	}
	if store.CheckSecrets(c.ctx, secretKey) == nil {
		return nil
	}
	own, usual := filepath.Join(target, "secret.key"), filepath.Join(util.DefaultDataDir(), "secret.key")
	switch {
	case strings.TrimSpace(os.Getenv("XRAYKEEPER_SECRET_KEY")) != "":
		return fmt.Errorf("the variable XRAYKEEPER_SECRET_KEY has another key than this workspace. For this workspace set it to the content of %s", quoted(own))
	case found:
		return fmt.Errorf("the server keys are encrypted, and %s has the key of another workspace. Do not replace it. When you work with this workspace, set the variable XRAYKEEPER_SECRET_KEY to the content of %s", quoted(usual), quoted(own))
	}
	return fmt.Errorf("the server keys are encrypted, and XrayKeeper reads the secret key only from %s. Copy %s there", quoted(usual), quoted(own))
}

func copyAge(created time.Time) string {
	text := created.UTC().Format("2006-01-02 15:04") + " UTC"
	if days := int(time.Since(created).Hours() / 24); days > 0 {
		text += ", " + counted(days, "day") + " ago"
	}
	return text
}

const workspaceCopyCheckName = "Workspace copy"

// checkWorkspaceCopy tells the age of the last encrypted copy of the workspace.
func (a *App) checkWorkspaceCopy() doctor.Check {
	check := doctor.Check{Name: workspaceCopyCheckName, Status: doctor.StatusPass, Hint: "Run `xraykeeper workspace export <folder>`, better to another drive or computer. Without a copy a broken disk takes all keys and users."}
	last, err := a.store.LastCopy(a.ctx)
	if err != nil {
		check.Status, check.Message, check.Details = doctor.StatusWarn, "the time of the last copy could not be read", []string{err.Error()}
		return check
	}
	if last.After(time.Now().Add(time.Hour)) {
		check.Status, check.Message = doctor.StatusWarn, "the clock was wrong at the last copy ("+copyAge(last)+"), so its age is not known"
		return check
	}
	if !last.IsZero() {
		check.Message = "last copy: " + copyAge(last)
		if time.Since(last) > copyDueAfter {
			check.Status = doctor.StatusWarn
		}
		return check
	}
	check.Message = "there is no copy of the keys and users outside this computer"
	servers, err := a.store.ListServers(a.ctx)
	if err != nil || slices.ContainsFunc(servers, func(srv model.Server) bool { return time.Since(srv.CreatedAt) > firstCopyAfter }) {
		check.Status = doctor.StatusWarn
	}
	return check
}
