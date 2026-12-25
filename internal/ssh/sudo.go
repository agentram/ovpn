package ssh

import (
	"context"
	"strings"
)

// sudoHelperDir holds the stand-in for sudo on servers that have none. It is outside the
// default PATH, so nothing but our own commands finds it.
var sudoHelperDir = "/usr/local/lib/xraykeeper"

// sudoHelper runs its arguments. The remote commands use no sudo option but -n; any other one
// could change what runs, so it is refused.
const sudoHelper = `#!/bin/sh
# Written by xraykeeper: this server has no sudo, and root does not need it.
if [ "${1-}" = -n ]; then shift; fi
case "${1-}" in
  -*) echo "this option of sudo needs the sudo package: $1" >&2; exit 1 ;;
esac
exec env "$@"`

type noSudoHelperKey struct{}

// WithoutSudoHelper returns ctx whose calls never write the stand-in for sudo: checks that
// promise to change nothing on the server handle root on their own.
func WithoutSudoHelper(ctx context.Context) context.Context {
	return context.WithValue(ctx, noSudoHelperKey{}, true)
}

// remoteCommand lets a command that uses sudo run for root on a server without the sudo program.
// Other users, commands without sudo and servers that have sudo run what they always did.
func remoteCommand(ctx context.Context, cfg Config, cmd string) string {
	if cfg.User != "root" || !strings.Contains(cmd, "sudo") || (ctx != nil && ctx.Value(noSudoHelperKey{}) == true) {
		return cmd
	}
	return sudoHelperPrefix(sudoHelperDir) + cmd
}

// sudoHelperPrefix puts the helper on PATH. A file, unlike a shell function, also works under
// timeout, xargs, nohup and a nested sh. It is replaced by a rename, so commands that run at the
// same time never see half of it.
func sudoHelperPrefix(dir string) string {
	return `if [ "$(id -u)" = 0 ] && ! command -v sudo >/dev/null 2>&1; then
xraykeeper_sudo='` + sudoHelper + `'
if [ "$(cat ` + dir + `/sudo 2>/dev/null)" != "$xraykeeper_sudo" ]; then
(umask 022; mkdir -p ` + dir + ` && printf '%s\n' "$xraykeeper_sudo" >` + dir + `/sudo.$$ && chmod 755 ` + dir + `/sudo.$$ && mv -f ` + dir + `/sudo.$$ ` + dir + `/sudo)
fi
PATH=` + dir + `:$PATH; export PATH
fi
`
}

// SudoHelperCleanup returns the command that removes the helper, or "" for a user who never has it.
func SudoHelperCleanup(cfg Config) string {
	if cfg.User != "root" {
		return ""
	}
	return "rm -rf " + sudoHelperDir
}
