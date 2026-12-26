package ssh

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

// MultiplexEnv turns connection reuse off when set to 0, false or off.
const MultiplexEnv = "XRAYKEEPER_SSH_MULTIPLEX"

// muxPersist bounds how long an idle master outlives a command that could not close it.
const muxPersist = "60"

// Mux shares one OpenSSH connection per server across the SSH calls of one
// command. Sessions reuse the master through a control socket in a private directory;
// the master still verifies the host key with the configured policy.
type Mux struct {
	mu     sync.Mutex
	dir    string
	used   map[string]Config
	closed bool
}

type muxKey struct{}

// NewMux returns a connection sharer, or nil when reuse is turned off. OpenSSH for Windows
// cannot share connections and fails when it is asked to.
func NewMux() *Mux {
	return newMux(runtime.GOOS)
}

func newMux(goos string) *Mux {
	if goos == "windows" {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv(MultiplexEnv))) {
	case "0", "false", "off", "no":
		return nil
	}
	return &Mux{used: map[string]Config{}}
}

// WithMux returns ctx carrying m for runners that execute under it.
func WithMux(ctx context.Context, m *Mux) context.Context {
	if m == nil {
		return ctx
	}
	return context.WithValue(ctx, muxKey{}, m)
}

type noMuxKey struct{}

// WithoutMux returns ctx whose calls open their own connection, as access and host-key
// checks need: they must not pass on a connection that authenticated earlier.
func WithoutMux(ctx context.Context) context.Context {
	return context.WithValue(ctx, noMuxKey{}, true)
}

// MuxFrom returns the connection sharer carried by ctx, if any.
func MuxFrom(ctx context.Context) *Mux {
	if ctx == nil || ctx.Value(noMuxKey{}) == true {
		return nil
	}
	m, _ := ctx.Value(muxKey{}).(*Mux)
	return m
}

// options returns the ssh options that route cfg through its shared connection.
func (m *Mux) options(cfg Config) []string {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	if m.dir == "" {
		dir, err := os.MkdirTemp(socketRoot(), "xraykeeper-ssh-")
		if err != nil {
			return nil
		}
		m.dir = dir
	}
	path := m.socket(cfg)
	m.used[path] = cfg
	// Keepalives end a master whose network path died (sleep, a network switch), so
	// later sessions open a new connection instead of hanging on the dead one.
	return []string{"-o", "ControlMaster=auto", "-o", "ControlPath=" + path, "-o", "ControlPersist=" + muxPersist,
		"-o", "ServerAliveInterval=10", "-o", "ServerAliveCountMax=3"}
}

// socket names the control socket for cfg. Every connection setting is part of the
// name, so servers that differ in identity or host-key policy never share a master.
func (m *Mux) socket(cfg Config) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%d\x00%s\x00%s\x00%t", cfg.User, cfg.Host, cfg.Port, cfg.IdentityFile, cfg.KnownHostsFile, cfg.StrictHostKey)))
	return m.dir + "/" + hex.EncodeToString(sum[:8])
}

// Close stops every shared connection and removes the socket directory.
func (m *Mux) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.closed = true
	for path, cfg := range m.used {
		if _, err := os.Stat(path); err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		args := append(sshArgs(cfg), "-o", "ControlPath="+path, "-O", "exit", "--", target(cfg))
		_ = exec.CommandContext(ctx, "ssh", args...).Run()
		cancel()
	}
	if m.dir != "" {
		_ = os.RemoveAll(m.dir)
	}
}

// socketRoot keeps socket paths short: macOS temp directories are long enough to
// exceed the Unix socket path limit.
func socketRoot() string {
	if info, err := os.Stat("/tmp"); err == nil && info.IsDir() {
		return "/tmp"
	}
	return os.TempDir()
}
