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
func passwordServer(t *testing.T, password, home string, change ...func(*cryptossh.ServerConfig)) (Config, cryptossh.PublicKey, *[]string) {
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
	for _, apply := range change {
		apply(config)
	}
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

func TestInstallKeyAnswersOnlyThePasswordQuestion(t *testing.T) {
	for name, tt := range map[string]struct {
		rounds [][]string
		echo   bool
		code   string
		sent   int
		notice string
	}{
		"password":              {[][]string{{"Password: "}}, false, "", 1, ""},
		"notice, then password": {[][]string{{"Password: "}}, false, "", 1, "Change your password every 90 days."},
		"password, then code":   {[][]string{{"Password: "}, {"Verification code: "}}, false, "SSH_PASSWORD_REFUSED", 1, ""},
		"visible question":      {[][]string{{"Code: "}}, true, "SSH_PASSWORD_REFUSED", 0, ""},
		"two questions":         {[][]string{{"Password: ", "Code: "}}, false, "SSH_PASSWORD_REFUSED", 0, ""},
		"expired password":      {[][]string{{"Password: "}, {"New password: "}}, false, "SSH_PASSWORD_CHANGE_REQUIRED", 1, ""},
	} {
		t.Run(name, func(t *testing.T) {
			sent := 0
			cfg, hostKey, _ := passwordServer(t, "", t.TempDir(), func(config *cryptossh.ServerConfig) {
				config.PasswordCallback = nil
				config.KeyboardInteractiveCallback = func(_ cryptossh.ConnMetadata, ask cryptossh.KeyboardInteractiveChallenge) (*cryptossh.Permissions, error) {
					for _, questions := range tt.rounds {
						echos := make([]bool, len(questions))
						for i := range echos {
							echos[i] = tt.echo
						}
						answers, err := ask("", tt.notice, questions, echos)
						if err != nil {
							return nil, err
						}
						for _, answer := range answers {
							if answer == "secret" {
								sent++
							}
						}
					}
					return nil, nil
				}
			})
			public, err := EnsureKey(filepath.Join(t.TempDir(), "key"))
			if err != nil {
				t.Fatal(err)
			}
			err = InstallKey(context.Background(), cfg, "secret", knownhosts.Line([]string{"127.0.0.1"}, hostKey), public)
			var access *AccessError
			code := ""
			if errors.As(err, &access) {
				code = access.Code()
			}
			if code != tt.code || (err == nil) != (tt.code == "") || sent != tt.sent {
				t.Errorf("%v, code %q; the password was sent %d times", err, code, sent)
			}
		})
	}
}

func TestInstallKeyNamesWhatFailedOnTheServer(t *testing.T) {
	for output, code := range map[string]string{
		"Password change required but no TTY available.": "SSH_PASSWORD_CHANGE_REQUIRED",
		"Read-only file system":                          "SSH_KEY_INSTALL_FAILED",
	} {
		// mkdir is the first program of the script.
		bin := t.TempDir()
		if err := os.WriteFile(filepath.Join(bin, "mkdir"), []byte("#!/bin/sh\necho '"+output+"' >&2\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		cfg, hostKey, _ := passwordServer(t, "right", t.TempDir())
		var access *AccessError
		if err := InstallKey(context.Background(), cfg, "right", knownhosts.Line([]string{"127.0.0.1"}, hostKey), "ssh-ed25519 AAAA new"); !errors.As(err, &access) || access.Code() != code {
			t.Errorf("%s: %v", output, err)
		}
	}
}

func TestEnsureKeyMakesOneKeyForConcurrentRuns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ssh", "id_ed25519")
	keys := make(chan string, 8)
	for range cap(keys) {
		go func() {
			key, err := EnsureKey(path)
			if err != nil {
				key = err.Error()
			}
			keys <- key
		}()
	}
	first := <-keys
	for range cap(keys) - 1 {
		if key := <-keys; key != first || !strings.HasPrefix(key, "ssh-ed25519 ") {
			t.Errorf("keys %q and %q", first, key)
		}
	}
	if files, _ := os.ReadDir(filepath.Dir(path)); len(files) != 1 {
		t.Errorf("left %v", files)
	}
}
