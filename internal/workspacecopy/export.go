package workspacecopy

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"xraykeeper/internal/backup"
	"xraykeeper/internal/model"
	"xraykeeper/internal/version"
)

// maxKeySize is far above any SSH key; a larger file is not one.
const maxKeySize = 1 << 20

// Export is a copy to be made.
type Export struct {
	DataDir string
	Servers []model.Server
	// SecretKey is the key that opens the encrypted values of the database, if there is one.
	SecretKey string
	plan      plan
}

// Prepare finds out what a copy of the workspace needs. It reads no keys.
func Prepare(dataDir string, servers []model.Server, secretKey string) (*Export, error) {
	dataDir, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	if dataDir, err = filepath.EvalSymlinks(dataDir); err != nil {
		return nil, err
	}
	return &Export{DataDir: dataDir, Servers: servers, SecretKey: secretKey, plan: planKeys(dataDir, servers)}, nil
}

// OutsideKeys returns the keys that are copied only when the operator wants it.
func (e *Export) OutsideKeys() []OutsideKey {
	var keys []OutsideKey
	for _, key := range e.plan.outside {
		if !within(e.DataDir, key.full) {
			keys = append(keys, key)
		}
	}
	return keys
}

// MissingKeys returns the keys that are saved for a server and do not exist.
func (e *Export) MissingKeys() []OutsideKey { return e.plan.missing }

// AgentServers returns the servers that are opened with a key of the SSH agent.
func (e *Export) AgentServers() []string { return e.plan.agent }

// SameOutsideKeys reports whether both would ask the same question about keys outside the workspace.
func (e *Export) SameOutsideKeys(other *Export) bool {
	return slices.EqualFunc(e.OutsideKeys(), other.OutsideKeys(), func(a, b OutsideKey) bool {
		return a.full == b.full && slices.Equal(a.Servers, b.Servers)
	})
}

// NewStage makes a folder for the parts of a copy that are not encrypted yet. It is in the workspace,
// where the same data is anyway. It removes what an interrupted export left, so only one export may
// run: the caller holds the writer lock.
func (e *Export) NewStage() (string, error) {
	work := filepath.Join(e.DataDir, workName)
	if err := os.MkdirAll(work, 0o700); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(work)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), stagePrefix) {
			if err := os.RemoveAll(filepath.Join(work, entry.Name())); err != nil {
				return "", err
			}
		}
	}
	return os.MkdirTemp(work, stagePrefix)
}

// Verify compares a copy that was restored into dir with the servers and keys of this workspace.
func (e *Export) Verify(restored *Restored, dir string, outsideKeys bool) error {
	if len(restored.Access) != len(e.Servers) {
		return errors.New("the copy has other servers than the workspace")
	}
	outside := map[string]string{}
	for _, key := range e.plan.outside {
		outside[key.name] = key.full
	}
	for i, srv := range e.Servers {
		got := restored.Access[i]
		if got.ID != srv.ID || got.Name != srv.Name || got.Role != srv.Role || got.Host != srv.Host || got.SSHUser != srv.SSHUser || got.SSHPort != srv.SSHPort || got.SSHStrictHostKey != srv.SSHStrictHostKey {
			return fmt.Errorf("the copy has another SSH access for %s than the workspace", srv.Name)
		}
		name := e.plan.keys[i].File
		if name == "" {
			continue
		}
		source, ok := outside[name]
		if !ok {
			source = filepath.Join(e.DataDir, filepath.FromSlash(name))
		} else if !outsideKeys && !within(e.DataDir, source) {
			continue // Left out, as the operator wanted.
		}
		want, err := readKey(source)
		if err != nil {
			return err
		}
		if saved, err := readKey(filepath.Join(dir, filepath.FromSlash(name))); err != nil || !bytes.Equal(saved, want) {
			return fmt.Errorf("the copy has another SSH key for %s than this computer", srv.Name)
		}
	}
	return nil
}

// Write writes the copy to out. It returns the files of the workspace folder that XrayKeeper does
// not know or cannot copy, which are left out. stage is an empty folder for temporary files.
func (e *Export) Write(ctx context.Context, out io.Writer, stage string, created time.Time, outsideKeys bool) (leftOut []string, err error) {
	manifest := Manifest{Created: created.UTC().Truncate(time.Second), Release: version.Current(), Servers: slices.Clone(e.plan.keys)}
	keys := map[string]string{}
	for _, key := range e.plan.outside {
		if outsideKeys || within(e.DataDir, key.full) {
			keys[key.name] = key.full
			continue
		}
		for i := range manifest.Servers {
			if manifest.Servers[i].File == key.name {
				manifest.Servers[i] = Key{ServerID: manifest.Servers[i].ServerID, Path: key.Path}
			}
		}
	}

	zipped := gzip.NewWriter(out)
	archive := tar.NewWriter(zipped)
	add := func(name string, content []byte) error {
		header := &tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o600, Size: int64(len(content)), ModTime: manifest.Created, Format: tar.FormatPAX}
		if err := archive.WriteHeader(header); err != nil {
			return err
		}
		_, err := archive.Write(content)
		return err
	}
	addFolder := func(name string) error {
		return archive.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: name, Mode: 0o700, ModTime: manifest.Created, Format: tar.FormatPAX})
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := add(manifestName, raw); err != nil {
		return nil, err
	}
	for i, name := range []string{databaseName, historyName} {
		source := filepath.Join(e.DataDir, filepath.FromSlash(name))
		if _, err := os.Stat(source); errors.Is(err, fs.ErrNotExist) && name != databaseName {
			continue
		}
		snapshot := filepath.Join(stage, strconv.Itoa(i)+".db")
		if err := backup.SnapshotDatabase(ctx, source, snapshot); err != nil {
			return nil, fmt.Errorf("copy %s: %w", name, err)
		}
		content, err := os.ReadFile(snapshot) // #nosec G304 -- a name in our own temporary folder.
		if err != nil {
			return nil, err
		}
		if err := add(name, content); err != nil {
			return nil, err
		}
	}
	secret := []byte(e.SecretKey + "\n")
	if e.SecretKey == "" {
		// Not in use, but the operator put it there.
		if secret, err = readOptional(filepath.Join(e.DataDir, secretKeyName)); err != nil {
			return nil, err
		}
	}
	if len(secret) > 0 {
		if err := add(secretKeyName, secret); err != nil {
			return nil, err
		}
	}
	hosts, err := e.knownHosts(ctx)
	if err != nil {
		return nil, err
	}
	if len(hosts) > 0 {
		if err := add(knownHostsName, hosts); err != nil {
			return nil, err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(keys)) {
		content, err := readKey(keys[name])
		if err != nil {
			return nil, err
		}
		if err := add(name, content); err != nil {
			return nil, err
		}
		// ssh does not need the public key, but it is handy for the panel of a provider.
		if public, err := readKey(keys[name] + ".pub"); err == nil {
			if err := add(name+".pub", public); err != nil {
				return nil, err
			}
		}
	}
	if leftOut, err = e.folders(ctx, add, addFolder); err != nil {
		return nil, err
	}
	return leftOut, errors.Join(archive.Close(), zipped.Close())
}

// folders adds the folders of the workspace and lists what stays behind.
func (e *Export) folders(ctx context.Context, add func(string, []byte) error, addFolder func(string) error) (leftOut []string, err error) {
	entries, err := os.ReadDir(e.DataDir)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		name := entry.Name()
		switch {
		case slices.Contains(copiedFiles, name), slices.Contains(notCopied, name), temporary(name):
		case slices.Contains(copiedDirs, name) && entry.IsDir():
			err := filepath.WalkDir(filepath.Join(e.DataDir, name), func(path string, entry fs.DirEntry, err error) error {
				if err != nil || temporary(path) || entry.Name() == ".DS_Store" {
					return err
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				rel, err := filepath.Rel(e.DataDir, path)
				if err != nil {
					return err
				}
				if rel = filepath.ToSlash(rel); rel == pendingPush {
					return nil
				}
				if entry.IsDir() {
					if allowedFolder(rel) {
						return addFolder(rel)
					}
					return nil
				}
				// The target of a link is not ours to read.
				if !entry.Type().IsRegular() || !allowed(rel) {
					leftOut = append(leftOut, rel)
					return nil
				}
				content, err := os.ReadFile(path) // #nosec G304 G122 -- a regular file in the operator's workspace.
				if errors.Is(err, fs.ErrNotExist) {
					return nil // Replaced meanwhile.
				}
				if err != nil {
					return err
				}
				return add(rel, content)
			})
			if err != nil {
				return nil, err
			}
		default:
			leftOut = append(leftOut, name)
		}
	}
	return leftOut, nil
}

// knownHosts returns the host keys of the workspace and, from other files such as
// ~/.ssh/known_hosts, only the lines about the servers.
func (e *Export) knownHosts(ctx context.Context) ([]byte, error) {
	own := filepath.Join(e.DataDir, knownHostsName)
	hosts, err := readOptional(own)
	if err != nil {
		return nil, err
	}
	if len(hosts) > 0 && !bytes.HasSuffix(hosts, []byte("\n")) {
		hosts = append(hosts, '\n')
	}
	for _, srv := range e.Servers {
		file := knownHostsFile(srv)
		if file == own {
			continue
		}
		lines, err := hostKeys(ctx, file, srv)
		if err != nil {
			return nil, err
		}
		for _, line := range lines {
			if !slices.Contains(strings.Split(string(hosts), "\n"), line) {
				hosts = append(hosts, line+"\n"...)
			}
		}
	}
	return hosts, nil
}

// knownHostsFile returns the full path of the file with the host key of a server.
func knownHostsFile(srv model.Server) string {
	file := srv.SSHKnownHostsFile
	if strings.TrimSpace(file) == "" {
		file = "~/.ssh/known_hosts"
	}
	return resolve(expand(file))
}

// ServerHostKeys returns the known_hosts lines that ssh would use for a server.
func ServerHostKeys(ctx context.Context, srv model.Server) ([]string, error) {
	return hostKeys(ctx, knownHostsFile(srv), srv)
}

// hostKeys returns the lines of a known_hosts file that ssh would use for a server. ssh-keygen knows
// hashed names and patterns.
func hostKeys(ctx context.Context, file string, srv model.Server) ([]string, error) {
	if info, err := os.Stat(file); err != nil || !info.Mode().IsRegular() {
		return nil, nil
	}
	names := []string{srv.Host}
	if srv.SSHPort != 0 && srv.SSHPort != 22 {
		// ssh looks for the name with the port first, and then for the name alone.
		names = append([]string{"[" + srv.Host + "]:" + strconv.Itoa(srv.SSHPort)}, names...)
	}
	for _, name := range names {
		output, err := exec.CommandContext(ctx, "ssh-keygen", "-F", name, "-f", file).Output() // #nosec G204 -- fixed program; the name is an argument of -F.
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			return nil, fmt.Errorf("read the host keys in %s: %w", file, err)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var lines []string
		for _, line := range strings.Split(string(output), "\n") {
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
				lines = append(lines, line)
			}
		}
		if len(lines) > 0 {
			return lines, nil
		}
	}
	return nil, nil
}

func readKey(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("read the SSH key: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxKeySize {
		return nil, fmt.Errorf("%s is not an SSH key", path)
	}
	content, err := os.ReadFile(path) // #nosec G304 -- the key file that the operator saved for a server.
	if err != nil {
		return nil, fmt.Errorf("read the SSH key: %w", err)
	}
	return content, nil
}

func readOptional(path string) ([]byte, error) {
	content, err := os.ReadFile(path) // #nosec G304 -- fixed names in the operator's workspace.
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return content, err
}

// within reports whether path is in the folder dir.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}

// regular reports whether full is a file directly in the folder dir of the workspace, without links.
func regular(dataDir, dir, full string) bool {
	folder, err := os.Lstat(filepath.Join(dataDir, dir))
	if err != nil || !folder.IsDir() {
		return false
	}
	file, err := os.Lstat(full)
	return err == nil && file.Mode().IsRegular()
}
