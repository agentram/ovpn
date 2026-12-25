package ssh

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	cryptossh "golang.org/x/crypto/ssh"
)

// EnsureKey returns the public half of the private key at path and makes the key when there is none.
func EnsureKey(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		_, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return "", err
		}
		block, err := cryptossh.MarshalPrivateKey(private, "xraykeeper")
		if err != nil {
			return "", err
		}
		raw = pem.EncodeToMemory(block)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return "", err
		}
		if raw, err = publishKey(path, raw); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	signer, err := cryptossh.ParsePrivateKey(raw)
	if err != nil {
		return "", fmt.Errorf("read the SSH key %s: %w", path, err)
	}
	return strings.TrimSpace(string(cryptossh.MarshalAuthorizedKey(signer.PublicKey()))) + " xraykeeper", nil
}

// publishKey puts a complete key at path. When another process was faster, its key counts.
func publishKey(path string, raw []byte) ([]byte, error) {
	file, err := os.CreateTemp(filepath.Dir(path), ".new-key-*") // readable only by the owner
	if err != nil {
		return nil, err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(raw)
	if err := errors.Join(err, file.Close()); err != nil {
		return nil, err
	}
	err = os.Link(file.Name(), path)
	if err != nil && !errors.Is(err, os.ErrExist) {
		// Some file systems have no links.
		err = createKey(path, raw)
	}
	if errors.Is(err, os.ErrExist) {
		return os.ReadFile(path)
	}
	return raw, err
}

func createKey(path string, raw []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(raw)
	if err := errors.Join(err, file.Close()); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}

// passwordChange matches what sshd and PAM say about a password that must be changed first.
func passwordChange(text string) bool {
	text = strings.ToLower(text)
	for _, sign := range []string{"password change required", "password has expired", "change your password", "new password", "current password"} {
		if strings.Contains(text, sign) {
			return true
		}
	}
	return false
}

// UnconfirmedHostKey reports a server that does not have the host key the operator confirmed.
func UnconfirmedHostKey(host string) error {
	return &AccessError{Host: host, code: "SSH_HOST_KEY_CHANGED", cause: "the host key is not the confirmed one"}
}

// installKeyScript adds the key from its input to the account once and keeps what is there.
const installKeyScript = `set -eu; umask 077; key=$(cat); mkdir -p "$HOME/.ssh"; file="$HOME/.ssh/authorized_keys"; touch "$file"
grep -qxF "$key" "$file" && exit 0
if [ -s "$file" ] && [ -n "$(tail -c 1 "$file")" ]; then echo >>"$file"; fi
printf '%s\n' "$key" >>"$file"`

// InstallKey logs in once with a password and adds publicKey to the account. The password is sent
// only to a server that proves to have the host key of knownHost, a confirmed line of a known_hosts
// file. It is not kept anywhere.
func InstallKey(ctx context.Context, cfg Config, password, knownHost, publicKey string) error {
	_, _, hostKey, _, _, err := cryptossh.ParseKnownHosts([]byte(knownHost))
	if err != nil {
		return fmt.Errorf("the host key of the server must be confirmed first: %w", err)
	}
	algorithms := []string{hostKey.Type()}
	if hostKey.Type() == cryptossh.KeyAlgoRSA {
		algorithms = []string{cryptossh.KeyAlgoRSASHA512, cryptossh.KeyAlgoRSASHA256}
	}
	port := cfg.Port
	if port == 0 {
		port = 22
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	address := net.JoinHostPort(cfg.Host, strconv.Itoa(port))
	conn, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", address)
	if err != nil {
		return &AccessError{Host: cfg.Host, code: "SSH_HOST_UNREACHABLE", cause: "the server did not answer", err: err}
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()

	refusedKey, mustChange, answered, asksMore := false, false, false, false
	sshConn, channels, requests, err := cryptossh.NewClientConn(conn, address, &cryptossh.ClientConfig{
		User: cfg.User,
		Auth: []cryptossh.AuthMethod{
			cryptossh.Password(password),
			cryptossh.KeyboardInteractive(func(_, instruction string, questions []string, echos []bool) ([]string, error) {
				// Before the password such words are only a notice of the server.
				mustChange = mustChange || answered && passwordChange(instruction+" "+strings.Join(questions, " "))
				if len(questions) == 0 {
					return nil, nil
				}
				// The password answers one hidden question, not a code or a visible field.
				if answered || mustChange || len(questions) != 1 || echos[0] {
					asksMore = true
					return nil, errors.New("the server asks for more than the password")
				}
				answered = true
				return []string{password}, nil
			}),
		},
		HostKeyAlgorithms: algorithms,
		HostKeyCallback: func(_ string, _ net.Addr, key cryptossh.PublicKey) error {
			if !bytes.Equal(key.Marshal(), hostKey.Marshal()) {
				refusedKey = true
				return errors.New("another host key")
			}
			return nil
		},
	})
	switch {
	case refusedKey || err != nil && strings.Contains(err.Error(), "no common algorithm for host key"):
		return UnconfirmedHostKey(cfg.Host)
	case err != nil && mustChange:
		return mustChangePassword(cfg.Host)
	case err != nil && asksMore && !answered:
		return &AccessError{Host: cfg.Host, code: "SSH_PASSWORD_REFUSED", cause: "the server asks for more than a password", err: errors.New("password login failed")}
	case err != nil && (asksMore || strings.Contains(err.Error(), "unable to authenticate")):
		return &AccessError{Host: cfg.Host, code: "SSH_PASSWORD_REFUSED", cause: "the server refused the password", err: errors.New("password login failed")}
	case err != nil:
		return &AccessError{Host: cfg.Host, code: "SSH_HOST_UNREACHABLE", cause: "the connection was closed", err: err}
	}
	client := cryptossh.NewClient(sshConn, channels, requests)
	defer client.Close()
	session, err := client.NewSession()
	if err != nil {
		return &AccessError{Host: cfg.Host, code: "SSH_KEY_INSTALL_FAILED", cause: "the server allows no commands after the login", err: err}
	}
	defer session.Close()
	session.Stdin = strings.NewReader(publicKey + "\n")
	if output, err := session.CombinedOutput(installKeyScript); err != nil {
		if passwordChange(string(output)) {
			return mustChangePassword(cfg.Host)
		}
		return &AccessError{Host: cfg.Host, code: "SSH_KEY_INSTALL_FAILED", cause: "the SSH key could not be added to the account", stderr: lastLine(string(output)), err: err}
	}
	return nil
}

func mustChangePassword(host string) error {
	return &AccessError{Host: host, code: "SSH_PASSWORD_CHANGE_REQUIRED", cause: "the server wants a new password first", err: errors.New("password change required")}
}
