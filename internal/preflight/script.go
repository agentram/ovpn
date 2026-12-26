// Package preflight tells whether a server can take an XrayKeeper installation before anything on it
// changes. The facts come from one read-only shell script, so a check costs one SSH session.
package preflight

import (
	"fmt"
	"strings"
)

// Port is a port that the stack publishes on the server.
type Port struct {
	Number int
	// UDP is set for a UDP port; the others are TCP.
	UDP bool
	// Loopback is set for a port that is published on 127.0.0.1 only.
	Loopback bool
	// Hint tells how to avoid the port when it is busy.
	Hint string
}

// Script returns the POSIX sh script that prints the facts Checks reads, one KEY=VALUE a line. It
// changes nothing and needs only the base system: no ss, no python. Listeners come from /proc,
// where every user can read them; their owners need root.
func Script(ports []Port) string {
	var tcp, udp []string
	for _, port := range ports {
		if port.UDP {
			udp = append(udp, fmt.Sprintf("%04X", port.Number))
		} else {
			tcp = append(tcp, fmt.Sprintf("%04X", port.Number))
		}
	}
	// 0A is a listening TCP socket, 07 an unconnected UDP one.
	var tables []string
	if len(tcp) > 0 {
		tables = append(tables, "/proc/net/tcp "+strings.Join(tcp, "|")+" 0A", "/proc/net/tcp6 "+strings.Join(tcp, "|")+" 0A")
	}
	if len(udp) > 0 {
		tables = append(tables, "/proc/net/udp "+strings.Join(udp, "|")+" 07", "/proc/net/udp6 "+strings.Join(udp, "|")+" 07")
	}
	return strings.Replace(script, "@TABLES@", strings.Join(tables, "\n"), 1)
}

const script = `LC_ALL=C; export LC_ALL
PATH="$PATH:/usr/local/sbin:/usr/sbin:/sbin"; export PATH
has() { command -v "$1" >/dev/null 2>&1; }
echo "TIME=$(date +%s)"
if [ "$(id -u)" = 0 ]; then
  as_root() { "$@"; }
  if has sudo && ! sudo -n true </dev/null >/dev/null 2>&1; then ACCESS=root_sudo_refused; else ACCESS=root; fi
elif ! has sudo; then
  as_root() { return 1; }; ACCESS=no_sudo
else
  as_root() { sudo -n "$@"; }
  if sudo -n true </dev/null >/dev/null 2>&1; then ACCESS=sudo; else ACCESS=sudo_refused; fi
fi
echo "ACCESS=$ACCESS"
echo "KERNEL=$(uname -s)"
echo "MACHINE=$(uname -m)"
for f in /etc/os-release /usr/lib/os-release; do
  if [ -r "$f" ]; then
    (. "$f"; echo "OS_ID=${ID-}"; echo "OS_VERSION=${VERSION_ID-}"; echo "OS_NAME=${PRETTY_NAME-}")
    break
  fi
done
while read -r key value _; do
  case "$key" in
  MemTotal:|MemAvailable:|SwapFree:) echo "${key%:}=$value" ;;
  esac
done 2>/dev/null </proc/meminfo
if has apt-get; then echo APT=1; fi
for tool in curl flock sha256sum tar; do
  if ! has "$tool"; then echo "MISSING=$tool"; fi
done
limit=""
if has timeout; then limit="timeout 10"; fi
data=/var/lib/docker
if has docker; then
  echo DOCKER=1
  if as_root docker compose version </dev/null >/dev/null 2>&1; then echo COMPOSE=1; fi
  root=$(as_root $limit docker info --format '{{.DockerRootDir}}' </dev/null 2>/dev/null) && [ -n "$root" ] && { echo DAEMON=1; data=$root; }
  as_root $limit docker ps -a --format 'CONTAINER={{.Names}}|{{.Label "com.docker.compose.project"}}|{{.Ports}}' </dev/null 2>/dev/null
fi
for dir in "$data" /opt; do
  while [ ! -d "$dir" ]; do dir=${dir%/*}; dir=${dir:-/}; done
  df -Pk "$dir" 2>/dev/null | { read -r _; read -r _ _ _ free _; echo "DISK=$dir|${free-}"; }
done
inodes=""
while read -r file ports state; do
  [ -r "$file" ] || continue
  table=${file##*/}
  echo "LISTENERS=$table"
  found=$(grep -E "^ *[0-9]+: [0-9A-F]+:($ports) [0-9A-F]+:0000 $state " "$file") || continue
  while read -r _ address _ _ _ _ _ _ _ inode _; do
    echo "LISTEN=$address $inode ${table%6}"
    inodes="$inodes $inode"
  done <<LINES
$found
LINES
done <<TABLES
@TABLES@
TABLES
if [ -n "$inodes" ]; then
  as_root sh -c 'ls -l /proc/[0-9]*/fd 2>/dev/null' </dev/null 2>/dev/null | awk -v want="$inodes " '
    /^\/proc\// { split($1, part, "/"); pid = part[3] }
    match($0, /socket:\[[0-9]+\]/) {
      inode = substr($0, RSTART + 8, RLENGTH - 9)
      if (index(want, " " inode " ") && !seen[inode]++) print inode, pid
    }' | while read -r inode pid; do
    echo "OWNER=$inode $pid $(as_root cat "/proc/$pid/comm" </dev/null 2>/dev/null)"
  done
fi
echo END=1`
