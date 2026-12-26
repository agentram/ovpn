package workspacecopy

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"

	"xraykeeper/internal/model"
	"xraykeeper/internal/sealedfile"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/store/local"
)

// Bounds of what a copy may unpack to, far above a real workspace.
const (
	maxFiles    = 100_000
	maxUnpacked = 4 << 30
	maxManifest = 1 << 20
)

// Restored is a workspace that was unpacked and checked.
type Restored struct {
	Manifest
	Access []model.Server
	Users  int
	// MissingKeys are the servers whose SSH key is not on this computer, with its place.
	MissingKeys map[string]string
	// Agent lists the servers that need a key of the SSH agent.
	Agent []string
	// UnknownHosts are the servers without a saved host key.
	UnknownHosts []string
	// HeldDelivery are the servers that get no subscriptions until the operator confirms it.
	HeldDelivery []string
}

// Restore unpacks a copy into the empty folder dir and checks it there. The saved paths are those
// of target, the place that dir gets later. An error leaves dir useless; the caller removes it.
func Restore(ctx context.Context, in io.Reader, dir, target string) (*Restored, error) {
	manifest, err := unpack(ctx, in, dir)
	if err != nil {
		return nil, err
	}
	store, err := local.Open(ctx, dir)
	if err != nil {
		return nil, err
	}
	restored, err := settle(ctx, store, manifest, dir, target)
	if err := errors.Join(err, store.Close()); err != nil {
		return nil, err
	}
	return restored, nil
}

func unpack(ctx context.Context, in io.Reader, dir string) (Manifest, error) {
	var manifest Manifest
	root, err := os.OpenRoot(dir)
	if err != nil {
		return manifest, err
	}
	defer root.Close()
	unzipped, err := gzip.NewReader(in)
	if err != nil {
		return manifest, readError(err)
	}
	content := &io.LimitedReader{R: unzipped, N: maxUnpacked}
	archive := tar.NewReader(content)
	seen := map[string]bool{}
	for {
		if err := ctx.Err(); err != nil {
			return manifest, err
		}
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return manifest, readError(err)
		}
		folder := header.Typeflag == tar.TypeDir
		if header.Typeflag != tar.TypeReg && !folder || !allowed(header.Name) || folder && !allowedFolder(header.Name) || seen[strings.ToLower(header.Name)] || len(seen) >= maxFiles {
			return manifest, fmt.Errorf("%w: unexpected content", sealedfile.ErrDamaged)
		}
		if first := len(seen) == 0; first != (header.Name == manifestName) {
			return manifest, fmt.Errorf("%w: it does not begin with its list", sealedfile.ErrDamaged)
		}
		seen[strings.ToLower(header.Name)] = true
		if header.Name == manifestName {
			raw, err := io.ReadAll(io.LimitReader(archive, maxManifest))
			if err != nil {
				return manifest, readError(err)
			}
			if json.Unmarshal(raw, &manifest) != nil || manifest.Created.IsZero() {
				return manifest, fmt.Errorf("%w: its list is not readable", sealedfile.ErrDamaged)
			}
			continue
		}
		if folder {
			err = root.MkdirAll(filepath.FromSlash(header.Name), 0o700)
		} else {
			err = write(root, header.Name, archive)
		}
		if err != nil {
			return manifest, err
		}
	}
	// Read to the end: only there the last part of the encryption and the checksum are checked.
	if _, err := io.Copy(io.Discard, content); err != nil {
		return manifest, readError(err)
	}
	if content.N <= 0 || !seen[databaseName] {
		return manifest, fmt.Errorf("%w: unexpected content", sealedfile.ErrDamaged)
	}
	if _, err := io.Copy(io.Discard, in); err != nil {
		return manifest, readError(err)
	}
	return manifest, nil
}

func write(root *os.Root, name string, content io.Reader) error {
	if folder := path.Dir(name); folder != "." {
		if err := root.MkdirAll(filepath.FromSlash(folder), 0o700); err != nil {
			return err
		}
	}
	file, err := root.OpenFile(filepath.FromSlash(name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(file, content); err != nil {
		_ = file.Close()
		return readError(err)
	}
	return errors.Join(file.Sync(), file.Close())
}

// readError keeps errors of the encryption and of the disk, and calls everything else damage.
func readError(err error) error {
	var known *sealedfile.Error
	var disk *fs.PathError
	if errors.As(err, &known) || errors.As(err, &disk) {
		return err
	}
	return fmt.Errorf("%w: %w", sealedfile.ErrDamaged, err)
}

// settle checks the database and points the servers to the keys and host keys in target.
func settle(ctx context.Context, store *local.Store, manifest Manifest, dir, target string) (*Restored, error) {
	if err := store.CheckIntegrity(ctx); err != nil {
		return nil, fmt.Errorf("%w: %w", sealedfile.ErrDamaged, err)
	}
	secret, err := readOptional(filepath.Join(dir, secretKeyName))
	if err != nil {
		return nil, err
	}
	if err := store.CheckSecrets(ctx, strings.TrimSpace(string(secret))); err != nil {
		return nil, fmt.Errorf("%w: %w", sealedfile.ErrDamaged, err)
	}
	servers, err := store.SSHAccess(ctx)
	if err != nil {
		return nil, err
	}
	for _, srv := range servers {
		if err := ssh.CheckTarget(srv.SSHUser, srv.Host); err != nil || unprintable(srv.Name) {
			return nil, fmt.Errorf("%w: a server has an address, an SSH user or a name that is not allowed", sealedfile.ErrDamaged)
		}
	}
	keys := map[int64]Key{}
	for _, key := range manifest.Servers {
		keys[key.ServerID] = key
	}
	restored := &Restored{Manifest: manifest, MissingKeys: map[string]string{}}
	hosts := filepath.Join(dir, knownHostsName)
	for i := range servers {
		srv := &servers[i]
		key, known := keys[srv.ID]
		if !known {
			return nil, fmt.Errorf("%w: its list does not have the server %s", sealedfile.ErrDamaged, srv.Name)
		}
		switch {
		case key.File != "":
			if !strings.HasPrefix(key.File, "ssh/") || !allowed(key.File) {
				return nil, fmt.Errorf("%w: unexpected content", sealedfile.ErrDamaged)
			}
			if _, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(key.File))); err != nil {
				return nil, fmt.Errorf("%w: the SSH key of %s is missing", sealedfile.ErrDamaged, srv.Name)
			}
			srv.SSHIdentityFile = filepath.Join(target, filepath.FromSlash(key.File))
		case unprintable(key.Path):
			return nil, fmt.Errorf("%w: unexpected content", sealedfile.ErrDamaged)
		case key.Path != "":
			srv.SSHIdentityFile = fromHome(key.Path)
			if _, err := os.Stat(srv.SSHIdentityFile); err != nil {
				restored.MissingKeys[srv.Name] = srv.SSHIdentityFile
			}
		default:
			srv.SSHIdentityFile = ""
			restored.Agent = append(restored.Agent, srv.Name)
		}
		lines, err := hostKeys(ctx, hosts, *srv)
		if err != nil {
			return nil, err
		}
		if len(lines) == 0 && srv.SSHStrictHostKey {
			restored.UnknownHosts = append(restored.UnknownHosts, srv.Name)
		}
		srv.SSHKnownHostsFile = filepath.Join(target, knownHostsName)
		if err := store.SetSSHFiles(ctx, srv.ID, srv.SSHIdentityFile, srv.SSHKnownHostsFile); err != nil {
			return nil, err
		}
	}
	restored.Access = servers
	if _, _, restored.Users, err = store.InventorySummary(ctx); err != nil {
		return nil, err
	}
	// The old computer may go on making copies in the same folder: --keep must not mix them.
	if err := store.ForgetCopyID(ctx); err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(dir, "delivery", "bundles")); err == nil {
		for _, srv := range servers {
			if delivers, err := store.SubscriptionDelivery(ctx, srv.ID); err != nil {
				return nil, err
			} else if delivers {
				restored.HeldDelivery = append(restored.HeldDelivery, srv.Name)
			}
		}
	}
	if len(restored.HeldDelivery) > 0 {
		if err := store.HoldDelivery(ctx); err != nil {
			return nil, err
		}
	}
	if err := store.MarkMoved(ctx); err != nil {
		return nil, err
	}
	return restored, store.SetLastCopy(ctx, manifest.Created)
}

func unprintable(value string) bool { return strings.ContainsFunc(value, unicode.IsControl) }
