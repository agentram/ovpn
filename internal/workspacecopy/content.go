// Package workspacecopy packs a workspace into one stream and restores it on another computer.
// sealedfile encrypts the stream.
package workspacecopy

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"xraykeeper/internal/model"
	"xraykeeper/internal/util"
)

// Names in a copy.
const (
	manifestName   = "manifest.json"
	databaseName   = "xraykeeper.db"
	secretKeyName  = "secret.key"
	knownHostsName = "known_hosts"
	historyName    = "observations/history.db"
	// outsidePrefix marks an SSH key that was not in the folder ssh of the workspace.
	outsidePrefix = "ssh/outside-"
)

var (
	copiedFiles = []string{databaseName, secretKeyName, knownHostsName, historyName}
	copiedDirs  = []string{"ssh", "secrets", "delivery"}
	// notCopied can be made again or belongs to this computer only.
	notCopied = []string{"backups", "operations", "observations", "geodata", workName, "managed-work", ".DS_Store"}
)

const (
	// workName is the folder of the workspace for temporary files, which are never copied.
	workName = "work"
	// stagePrefix marks the folder of one running export in it.
	stagePrefix = "copy-"
	// pendingPush makes the next check send the subscriptions to the servers. A copy may be old, so a
	// restored workspace must not do that by itself.
	pendingPush = "delivery/push-pending"
)

// OwnName reports a name that XrayKeeper makes in the folder of a workspace.
func OwnName(name string) bool {
	return slices.Contains(copiedFiles, name) || slices.Contains(copiedDirs, name) || slices.Contains(notCopied, name)
}

// Manifest is the first file of a copy.
type Manifest struct {
	Created time.Time `json:"created"`
	// Release is the version of XrayKeeper that made the copy.
	Release string `json:"release"`
	Servers []Key  `json:"servers"`
}

// Key says which SSH key opens a server. A server without both names uses the SSH agent.
type Key struct {
	ServerID int64 `json:"server_id"`
	// File is the name of the key in the copy.
	File string `json:"file,omitempty"`
	// Path is where the key was, when the copy does not have it. "~/" stands for the home folder.
	Path string `json:"path,omitempty"`
}

// allowed reports whether a copy may hold a file with this name. Export and import share the rule,
// so a copy cannot write anywhere else, and nothing is exported that an import refuses.
func allowed(name string) bool {
	if name == manifestName || slices.Contains(copiedFiles, name) {
		return true
	}
	if name == pendingPush {
		return false
	}
	parts := strings.Split(name, "/")
	if len(parts) < 2 || len(parts) > 3 || !slices.Contains(copiedDirs, parts[0]) || len(parts) == 3 && parts[0] != "delivery" {
		return false
	}
	for _, part := range parts {
		if part == "" || strings.HasPrefix(part, "..") || part == "." || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") ||
			strings.ContainsFunc(part, func(r rune) bool { return r < ' ' || r == 0x7f || strings.ContainsRune(`\:*?"<>|`, r) }) {
			return false
		}
	}
	// The rest of what Windows does not allow, such as the name of a device.
	return path.Clean(name) == name && filepath.IsLocal(filepath.FromSlash(name))
}

// allowedFolder reports a folder that is kept also when it is empty: publishing subscriptions stops
// when the folder of its bundles is gone.
func allowedFolder(name string) bool {
	return allowed(name) && strings.Count(name, "/") == 1 && strings.HasPrefix(name, "delivery/")
}

// temporary reports files of running commands.
func temporary(name string) bool {
	for _, suffix := range []string{"-wal", "-shm", "-journal", ".tmp", ".lock"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

// fromHome replaces "~/", which ssh understands too, with the home folder.
func fromHome(saved string) string {
	if rest, ok := strings.CutPrefix(filepath.ToSlash(saved), "~/"); ok {
		return filepath.Join(util.HomeDir(), filepath.FromSlash(rest))
	}
	return saved
}

// expand returns the full path of a saved path.
func expand(saved string) string {
	saved = fromHome(saved)
	if full, err := filepath.Abs(saved); err == nil {
		return full
	}
	return saved
}

// portable writes a path of the home folder with "~/", so that it fits another account.
func portable(full string) string {
	if rel, err := filepath.Rel(util.HomeDir(), full); err == nil && filepath.IsLocal(rel) {
		return "~/" + filepath.ToSlash(rel)
	}
	return full
}

// resolve follows links, so that a path says where a file really is. The file itself may be missing.
func resolve(full string) string {
	if real, err := filepath.EvalSymlinks(full); err == nil {
		return real
	}
	if folder, err := filepath.EvalSymlinks(filepath.Dir(full)); err == nil {
		return filepath.Join(folder, filepath.Base(full))
	}
	return full
}

// OutsideKey is an SSH key that servers use and that is not in the folder of the workspace.
type OutsideKey struct {
	Path    string // for people, with "~/"
	Servers []string
	full    string // where the file really is
	name    string
}

// plan is where the SSH keys of the servers are.
type plan struct {
	keys    []Key
	outside []OutsideKey
	missing []OutsideKey // saved for a server, but there is no such file
	agent   []string     // servers without a key file
}

// planKeys decides under which name each key goes into the copy. Keys inside the workspace are
// always copied. dataDir has no links in it.
func planKeys(dataDir string, servers []model.Server) plan {
	var p plan
	taken := map[string]bool{}
	entries, _ := os.ReadDir(filepath.Join(dataDir, "ssh"))
	for _, entry := range entries {
		taken[strings.ToLower("ssh/"+entry.Name())] = true
	}
	use := func(list []OutsideKey, saved, full, server string, name func() string) ([]OutsideKey, string) {
		i := slices.IndexFunc(list, func(key OutsideKey) bool { return key.full == full })
		if i < 0 {
			i = len(list)
			list = append(list, OutsideKey{Path: portable(saved), full: full, name: name()})
		}
		list[i].Servers = append(list[i].Servers, server)
		return list, list[i].name
	}
	for _, srv := range servers {
		if strings.TrimSpace(srv.SSHIdentityFile) == "" {
			p.keys = append(p.keys, Key{ServerID: srv.ID})
			p.agent = append(p.agent, srv.Name)
			continue
		}
		saved := expand(srv.SSHIdentityFile)
		full := resolve(saved)
		if name := "ssh/" + filepath.Base(full); filepath.Dir(full) == filepath.Join(dataDir, "ssh") && allowed(name) && regular(dataDir, "ssh", full) {
			p.keys = append(p.keys, Key{ServerID: srv.ID, File: name})
			continue
		}
		if _, err := os.Stat(full); errors.Is(err, fs.ErrNotExist) {
			// ssh goes on without such a file and tries the keys of the agent.
			p.missing, _ = use(p.missing, saved, full, srv.Name, func() string { return "" })
			p.keys = append(p.keys, Key{ServerID: srv.ID, Path: portable(saved)})
			continue
		}
		var name string
		p.outside, name = use(p.outside, saved, full, srv.Name, func() string { return outsideName(filepath.Base(saved), taken) })
		p.keys = append(p.keys, Key{ServerID: srv.ID, File: name})
	}
	return p
}

// outsideName makes a safe name that no other key has, also where case does not count.
func outsideName(base string, taken map[string]bool) string {
	safe := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			return r
		}
		return '-'
	}, base)
	name := outsidePrefix + safe
	for taken[strings.ToLower(name)] || taken[strings.ToLower(name)+".pub"] {
		name += "-2"
	}
	taken[strings.ToLower(name)] = true
	return name
}
