// Package sshtest provides a fake OpenSSH for tests: it models handshakes, sessions and
// connection reuse through a control socket, and logs each of them.
package sshtest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeSSH stands in for OpenSSH. A connection without a live control socket costs a
// handshake; with ControlPath it leaves a marker that later sessions reuse, as a master
// would. It logs each handshake, session and control command.
// Script is the fake ssh. FAKE_SSH_HANDSHAKE and FAKE_SSH_RTT set their delays.
const Script = `#!/bin/sh
cp=""; op=""; prev=""
for a in "$@"; do
  if [ "$prev" = "-o" ]; then case "$a" in ControlPath=*) cp="${a#ControlPath=}";; esac; fi
  if [ "$prev" = "-O" ]; then op="$a"; fi
  prev="$a"
done
if [ -n "$op" ]; then echo "control $op $*" >> "$FAKE_SSH_LOG"; rm -f "$cp"; exit 0; fi
if [ -z "$cp" ] || [ ! -e "$cp" ]; then
  echo "handshake $*" >> "$FAKE_SSH_LOG"
  sleep "${FAKE_SSH_HANDSHAKE:-0}"
  if [ -n "$cp" ]; then : > "$cp"; fi
fi
echo "session" >> "$FAKE_SSH_LOG"
sleep "${FAKE_SSH_RTT:-0}"
case "$prev" in
  *XRAYKEEPER_SETTINGS_END*) printf 'XRAYKEEPER_AGENT_HOST_PORT=19000\nCONFIG\n{"dns":{"servers":["9.9.9.9","149.112.112.112"]},"inbounds":[{}]}\nXRAYKEEPER_SETTINGS_END\n';;
  *XRAYKEEPER_CONFIG_END*) printf '{"inbounds":[{"tag":"vless-reality","settings":{"clients":[]}}]}\nXRAYKEEPER_CONFIG_END\n';;
  *'ps --all --format json'*) printf '[{"Service":"xray","State":"running"},{"Service":"xraykeeper-agent","State":"running"},{"Service":"haproxy","State":"running"}]';;
  *'echo EXISTS_'*) printf '%s\n' "$prev" | grep -o 'EXISTS_[A-Za-z0-9_]*=1' | sort -u;;
  *flock*) printf 'XRAYKEEPER_LOCKED\n'; cat > /dev/null;;
  *xraykeeper_post*)
    printf '%s\n' "$prev" | grep '^xraykeeper_post ' | while read -r _; do printf '{}\nXRAYKEEPER_HTTP_STATUS:200\n'; done;;
  *XRAYKEEPER_HTTP_STATUS*)
    case "$prev" in *quota/status*) printf '{"users":[]}';; *) printf '{}';; esac
    printf '\nXRAYKEEPER_HTTP_STATUS:200';;
  *'"privateKey"'*sha256sum*) echo none;;
  *'cat > '*) cat > "${FAKE_SSH_STDIN:-/dev/null}";;
esac
exit 0
`

// Install puts the fake ssh first on PATH and returns the log path.
func Install(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(Script), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "calls.log")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_SSH_LOG", log)
	t.Setenv("XRAYKEEPER_SSH_MULTIPLEX", "")
	return log
}

// Count returns the log lines that start with prefix: "handshake", "session" or "control".
func Count(t *testing.T, log, prefix string) int {
	t.Helper()
	raw, err := os.ReadFile(log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	n := 0
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, prefix) {
			n++
		}
	}
	return n
}
