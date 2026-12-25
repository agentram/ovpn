package ssh

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	cryptossh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// passwordServer runs the received command with sh in home, as a real account would.
func passwordServer(t *testing.T, password, home string) (Config, cryptossh.PublicKey, *[]string) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := cryptossh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	received := &[]string{}
	config := &cryptossh.ServerConfig{PasswordCallback: func(_ cryptossh.ConnMetadata, got []byte) (*cryptossh.Permissions, error) {
		*received = append(*received, string(got))
		if string(got) != password {
			return nil, errors.New("wrong")
		}
		return nil, nil
	}}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_, channels, requests, err := cryptossh.NewServerConn(conn, config)
			if err != nil {
				_ = conn.Close()
				continue
			}
			go cryptossh.DiscardRequests(requests)
			for channel := range channels {
				stream, requests, err := channel.Accept()
				if err != nil {
					return
				}
				for request := range requests {
					_ = request.Reply(request.Type == "exec", nil)
					if request.Type != "exec" {
						continue
					}
					cmd := exec.Command("sh", "-c", string(request.Payload[4:]))
					cmd.Env = append(os.Environ(), "HOME="+home)
					cmd.Stdin, cmd.Stdout, cmd.Stderr = stream, stream, stream.Stderr()
					status := byte(0)
					if cmd.Run() != nil {
						status = 1
					}
					_, _ = stream.SendRequest("exit-status", false, []byte{0, 0, 0, status})
					_ = stream.Close()
				}
			}
		}
	}()
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	number, _ := strconv.Atoi(port)
	return Config{Host: "127.0.0.1", Port: number, User: "root"}, signer.PublicKey(), received
}

func TestInstallKeyWithPassword(t *testing.T) {
	home := t.TempDir()
	cfg, hostKey, received := passwordServer(t, "right", home)
	line := knownhosts.Line([]string{"127.0.0.1"}, hostKey)
	path := filepath.Join(t.TempDir(), "ssh", "id_ed25519")
	public, err := EnsureKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("private key: %v, %v", info, err)
	}
	if again, err := EnsureKey(path); err != nil || again != public {
		t.Fatalf("the key changed: %q, %v", again, err)
	}

	var access *AccessError
	if err := InstallKey(context.Background(), cfg, "wrong", line, public); !errors.As(err, &access) || access.Code() != "SSH_PASSWORD_REFUSED" || strings.Contains(err.Error(), "wrong") {
		t.Fatalf("wrong password: %v", err)
	}

	// A key that is there already stays, also when its line has no end.
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	keys := filepath.Join(home, ".ssh", "authorized_keys")
	if err := os.WriteFile(keys, []byte("ssh-ed25519 AAAA first"), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := InstallKey(context.Background(), cfg, "right", line, public); err != nil {
			t.Fatal(err)
		}
	}
	if raw, _ := os.ReadFile(keys); string(raw) != "ssh-ed25519 AAAA first\n"+public+"\n" {
		t.Fatalf("authorized_keys: %q", raw)
	}

	// Another host key: the password must not leave the computer.
	*received = nil
	_, other, _ := passwordServer(t, "x", t.TempDir())
	err = InstallKey(context.Background(), cfg, "right", knownhosts.Line([]string{"127.0.0.1"}, other), public)
	if !errors.As(err, &access) || access.Code() != "SSH_HOST_KEY_CHANGED" || len(*received) != 0 {
		t.Fatalf("another host key: %v, passwords received: %d", err, len(*received))
	}
	if err := InstallKey(context.Background(), cfg, "right", "", public); err == nil || len(*received) != 0 {
		t.Fatalf("no confirmed key: %v", err)
	}
}
