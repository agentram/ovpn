package cli

import (
	"context"
	"path/filepath"
	"strings"

	"xraykeeper/internal/app/dto"
	"xraykeeper/internal/ssh"

	"github.com/spf13/cobra"
	cryptossh "golang.org/x/crypto/ssh"
)

// workspaceKey is the SSH key that XrayKeeper makes for servers that came with a password.
func workspaceKey(dataDir string) string { return filepath.Join(dataDir, "ssh", "id_ed25519") }

// confirmedHostKey returns the known_hosts line of the key with this fingerprint.
func confirmedHostKey(keys []hostKey, host, fingerprint string) (string, error) {
	for _, key := range keys {
		if key.Fingerprint == fingerprint {
			return key.Line, nil
		}
	}
	return "", ssh.UnconfirmedHostKey(host)
}

// preferredHostKey picks the key that ssh itself asks for first.
func preferredHostKey(keys []hostKey) hostKey {
	for _, key := range keys {
		if strings.Contains(key.Line, cryptossh.KeyAlgoED25519) {
			return key
		}
	}
	return keys[0]
}

// installAccess adds the key of the workspace to the server with a password that is used once.
func installAccess(ctx context.Context, dataDir string, cfg ssh.Config, password, hostKeyLine string) (string, error) {
	path := workspaceKey(dataDir)
	public, err := ssh.EnsureKey(path)
	if err != nil {
		return "", &detailedError{code: "SSH_KEY_INSTALL_FAILED", detail: err}
	}
	return path, ssh.InstallKey(ctx, cfg, password, hostKeyLine, public)
}

// InstallAccess is the first login of the Desk wizard to a server that has only a password.
func (d *deskControl) InstallAccess(ctx context.Context, r dto.AccessRequest) (dto.Access, error) {
	cmd := &cobra.Command{}
	cmd.SetContext(ctx)
	keys, err := scanHostKeysFn(cmd, r.Host, r.Port)
	if err != nil {
		return dto.Access{}, err
	}
	line, err := confirmedHostKey(keys, r.Host, r.Fingerprint)
	if err != nil {
		return dto.Access{}, err
	}
	path, err := installAccess(ctx, d.dataDir, ssh.Config{Host: r.Host, Port: r.Port, User: r.User}, r.Password, line)
	if err != nil {
		return dto.Access{}, err
	}
	return dto.Access{Identity: path}, nil
}
