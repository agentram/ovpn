package local

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	"xraykeeper/internal/util"
)

const (
	privateDirMode  = 0o700
	privateFileMode = 0o600
)

// Files and folders of a workspace that hold keys, users or history.
var (
	privateFiles = []string{"xraykeeper.db", "xraykeeper.db-wal", "xraykeeper.db-shm", "xraykeeper.db-journal", "secret.key", "known_hosts"}
	privateDirs  = []string{"backups", "operations", "observations", "delivery", "secrets", "ssh"}
)

var unprotectedWarning sync.Once

// chmodInRoot is replaced in tests.
var chmodInRoot = (*os.Root).Chmod

// protectWorkspace closes the workspace to other accounts of this computer. It changes the
// workspace folder and what XrayKeeper keeps in it, never a parent folder or the target of a link.
// A file system or an owner that does not allow this gets a warning, not an error.
func protectWorkspace(dataDir string) {
	if runtime.GOOS == "windows" {
		// Windows has no such modes; the access list of the user's profile protects the folder.
		return
	}
	changed, err := tightenWorkspace(dataDir)
	if err != nil {
		unprotectedWarning.Do(func() {
			slog.Warn("other accounts of this computer may be able to read the workspace", "path", dataDir, "error", err)
		})
	}
	if changed {
		slog.Info("closed the workspace to other accounts of this computer", "path", dataDir)
	}
}

// tightenWorkspace reports whether it changed a mode, and what it could not change.
func tightenWorkspace(dataDir string) (changed bool, err error) {
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return false, err
	}
	defer root.Close()
	var failures []error
	tighten := func(name string, mode fs.FileMode) {
		info, err := root.Lstat(name)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				failures = append(failures, err)
			}
			return
		}
		// Links and special files are not ours to change.
		if !info.IsDir() && !info.Mode().IsRegular() || info.IsDir() != (mode == privateDirMode) || info.Mode().Perm()&0o077 == 0 {
			return
		}
		if err := chmodInRoot(root, name, mode); err != nil {
			failures = append(failures, err)
			return
		}
		// Some file systems accept the change and ignore it.
		if info, err = root.Lstat(name); err == nil && info.Mode().Perm()&0o077 != 0 {
			failures = append(failures, errors.New("the file system does not keep access modes"))
			return
		}
		changed = true
	}
	if info, err := root.Stat("."); err == nil && !sharedDirectory(info) {
		tighten(".", privateDirMode)
	}
	for _, name := range privateFiles {
		tighten(name, privateFileMode)
	}
	for _, dir := range privateDirs {
		if info, err := root.Lstat(dir); err != nil || !info.IsDir() {
			continue
		}
		tighten(dir, privateDirMode)
		entries, err := fs.ReadDir(root.FS(), dir)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		for _, entry := range entries {
			if entry.Type().IsRegular() {
				tighten(filepath.Join(dir, entry.Name()), privateFileMode)
			}
		}
	}
	return changed, errors.Join(failures...)
}

// sharedDirectory reports a folder that serves more than the workspace even when the operator
// names it as the workspace: the home folder, the file system root or a folder such as /tmp.
// The files of the workspace in it are still protected.
func sharedDirectory(info fs.FileInfo) bool {
	if info.Mode()&fs.ModeSticky != 0 {
		return true
	}
	for _, path := range []string{util.HomeDir(), string(filepath.Separator)} {
		if other, err := os.Stat(path); err == nil && os.SameFile(info, other) {
			return true
		}
	}
	return false
}

// createPrivate creates an empty file for SQLite, which would otherwise create the database
// readable by everyone. SQLite gives its -wal and -shm files the mode of the database.
func createPrivate(path string) {
	if f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, privateFileMode); err == nil { // #nosec G304 -- fixed name in the operator's workspace.
		_ = f.Close()
	}
}
