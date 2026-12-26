package preflight

import (
	"cmp"
	"encoding/hex"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"xraykeeper/internal/doctor"
)

// IDs of the checks. A port check is PortID.
const (
	CheckSSH     = "ssh"
	CheckAccess  = "access"
	CheckSystem  = "system"
	CheckCPU     = "architecture"
	CheckMemory  = "memory"
	CheckDisk    = "disk"
	CheckDocker  = "docker"
	CheckTools   = "tools"
	CheckClock   = "clock"
	checkResults = "results"
)

// PortID is the ID of the check of one TCP port.
func PortID(port int) string { return fmt.Sprintf("port_%d", port) }

func (p Port) network() string {
	if p.UDP {
		return "udp"
	}
	return "tcp"
}

// Limits, in KiB. A failure is a point where the installation cannot finish; a warning is where the
// server works, but has little room left.
const (
	mib = 1024

	// Docker, Xray and the agent run in about 150 MiB. Installing packages needs more for a while.
	memoryFail = 150 * mib
	memoryWarn = 400 * mib
	// The stack already runs, so what is free now is on top of it.
	memoryWarnInstalled = 100 * mib

	// Docker takes about 500 MiB, the images 350 MiB and one copy of our files 35 MiB.
	diskFailNoDocker = 1024 * mib
	diskFailDocker   = 500 * mib
	// A deploy keeps three more copies of our files while it runs.
	diskFailInstalled = 150 * mib
	// Seven snapshots, container logs and the next images need the rest.
	diskWarn          = 3 * 1024 * mib
	diskWarnInstalled = 1024 * mib
)

// Clock differences. Setup codes live for 30 minutes and access ends at a set time, so minutes
// matter. With an hour, a new TLS certificate or package list is "not valid yet" for the server.
const (
	clockWarn = 90 * time.Second
	clockFail = time.Hour
)

// Target is what the server must be able to run.
type Target struct {
	Ports []Port
	// Arch is the processor type that the operator set for the server programs; empty when they follow
	// the server.
	Arch string
}

// Facts is the output of Script with the local time around the call.
type Facts struct {
	Output        string
	Before, After time.Time
}

type container struct {
	name  string
	ours  bool
	ports string
}

type listener struct {
	address netip.AddrPort
	inode   string
	network string
}

type facts struct {
	one        map[string]string
	missing    []string
	containers []container
	disks      map[string]int64
	listeners  []listener
	tables     map[string]bool
	owners     map[string]string
}

// Checks judges the facts. The checks come in a fixed order.
func Checks(in Facts, target Target) []doctor.Check {
	f, ok := parse(in.Output)
	if !ok {
		return []doctor.Check{{
			ID: checkResults, Name: "Server check", Status: doctor.StatusFail,
			Message: "the server answered, but the check did not finish",
			Hint:    "Log in with the same user over SSH and make sure that it gets an ordinary shell, then repeat.",
		}}
	}
	checks := []doctor.Check{f.access(), f.system(), f.cpu(target.Arch), f.memory(), f.disk(), f.docker(), f.tools()}
	for _, port := range target.Ports {
		checks = append(checks, f.port(port))
	}
	return append(checks, f.clock(in.Before, in.After))
}

func parse(output string) (facts, bool) {
	f := facts{one: map[string]string{}, disks: map[string]int64{}, owners: map[string]string{}, tables: map[string]bool{}}
	for _, line := range strings.Split(output, "\n") {
		key, value, found := strings.Cut(strings.TrimSpace(line), "=")
		if !found {
			continue
		}
		value = printable(value)
		switch key {
		case "MISSING":
			f.missing = append(f.missing, value)
		case "CONTAINER":
			if p := strings.SplitN(value, "|", 3); len(p) == 3 {
				f.containers = append(f.containers, container{name: p[0], ours: p[1] == "xraykeeper", ports: p[2]})
			}
		case "DISK":
			dir, free, _ := strings.Cut(value, "|")
			if n, err := strconv.ParseInt(free, 10, 64); err == nil {
				f.disks[dir] = n
			}
		case "LISTENERS":
			f.tables[strings.TrimSuffix(value, "6")] = true
		case "LISTEN":
			address, rest, _ := strings.Cut(value, " ")
			inode, network, _ := strings.Cut(rest, " ")
			if a, err := procAddress(address); err == nil {
				f.listeners = append(f.listeners, listener{a, inode, cmp.Or(network, "tcp")})
			}
		case "OWNER":
			if p := strings.SplitN(value, " ", 3); len(p) == 3 && p[2] != "" {
				f.owners[p[0]] = fmt.Sprintf("%s (process %s)", p[2], p[1])
			}
		default:
			f.one[key] = value
		}
	}
	return f, f.one["END"] == "1"
}

// printable drops control characters: a process chooses its own name, and it ends up in a terminal.
func printable(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, s))
}

// procAddress reads an address of /proc/net/tcp: 32-bit groups in the byte order of the server.
// Both processor types that we support are little-endian.
func procAddress(s string) (netip.AddrPort, error) {
	host, port, _ := strings.Cut(s, ":")
	raw, err := hex.DecodeString(host)
	if err != nil || len(raw)%4 != 0 {
		return netip.AddrPort{}, fmt.Errorf("invalid address %q", s)
	}
	for i := 0; i < len(raw); i += 4 {
		slices.Reverse(raw[i : i+4])
	}
	addr, ok := netip.AddrFromSlice(raw)
	n, err := strconv.ParseUint(port, 16, 16)
	if !ok || err != nil {
		return netip.AddrPort{}, fmt.Errorf("invalid address %q", s)
	}
	return netip.AddrPortFrom(addr.Unmap(), uint16(n)), nil
}

// installed reports whether the server already has our containers.
func (f facts) installed() bool {
	return slices.ContainsFunc(f.containers, func(c container) bool { return c.ours })
}

func (f facts) number(key string) (int64, bool) {
	n, err := strconv.ParseInt(f.one[key], 10, 64)
	return n, err == nil
}

func (f facts) hasRoot() bool { return f.one["ACCESS"] == "root" || f.one["ACCESS"] == "sudo" }

func (f facts) access() doctor.Check {
	check := doctor.Check{ID: CheckAccess, Name: "Administrator rights", Status: doctor.StatusFail}
	const useRoot = "or log in as root: `xraykeeper server set-ssh <server> --ssh-user root`."
	switch f.one["ACCESS"] {
	case "root":
		check.Status, check.Message = doctor.StatusPass, "logged in as root"
	case "sudo":
		check.Status, check.Message = doctor.StatusPass, "sudo works without a password"
	case "no_sudo":
		check.Message = "the user is not root and the server has no sudo program"
		check.Hint = "Install sudo and allow this user to use it without a password, " + useRoot
	case "root_sudo_refused":
		check.Message = "the server has sudo, but root may not use it"
		check.Hint = "Add the line `root ALL=(ALL:ALL) ALL` with `visudo`, or remove the sudo package."
	default:
		check.Message = "sudo asks this user for a password or refuses it"
		check.Hint = "Run `sudo visudo -f /etc/sudoers.d/xraykeeper` on the server and add the line `<user> ALL=(ALL) NOPASSWD:ALL`, " + useRoot
	}
	return check
}

// oldestSystem holds the first versions that we test and support.
var oldestSystem = map[string]float64{"debian": 12, "ubuntu": 22.04}

func (f facts) system() doctor.Check {
	name := f.one["OS_NAME"]
	if name == "" {
		name = strings.TrimSpace(f.one["OS_ID"] + " " + f.one["OS_VERSION"])
	}
	if name == "" {
		name = "unknown system"
	}
	check := doctor.Check{ID: CheckSystem, Name: "Operating system", Status: doctor.StatusPass, Message: name}
	const supported = "Debian 12 or newer and Ubuntu 22.04 or newer are supported."
	if f.one["KERNEL"] != "Linux" {
		check.Status, check.Message = doctor.StatusFail, "the server does not run Linux"
		check.Hint = "Install Linux on it: " + supported
		return check
	}
	oldest, known := oldestSystem[f.one["OS_ID"]]
	version, err := strconv.ParseFloat(f.one["OS_VERSION"], 64)
	if known && err == nil && version >= oldest {
		return check
	}
	if f.one["APT"] != "1" && (f.one["DOCKER"] != "1" || f.one["COMPOSE"] != "1") {
		check.Status, check.Message = doctor.StatusFail, name+": Docker cannot be installed here, there is no apt-get"
		check.Hint = "Reinstall the server: " + supported + " Another system works only with Docker and its compose plugin already installed."
		return check
	}
	check.Status, check.Message = doctor.StatusWarn, name+" is not tested with XrayKeeper"
	check.Hint = supported + " The installation may still work."
	return check
}

// processors maps the names of uname to those of Go.
var processors = map[string]string{
	"x86_64": "amd64", "amd64": "amd64", "aarch64": "arm64", "arm64": "arm64", "i386": "386", "i686": "386",
	"armv6l": "arm", "armv7l": "arm", "armv8l": "arm", "riscv64": "riscv64", "s390x": "s390x", "ppc64le": "ppc64le", "loongarch64": "loong64",
}

// GOARCH returns the Go name of a processor that uname reports, or an empty string.
func GOARCH(machine string) string { return processors[strings.TrimSpace(machine)] }

func (f facts) cpu(want string) doctor.Check {
	machine := f.one["MACHINE"]
	check := doctor.Check{ID: CheckCPU, Name: "Processor", Status: doctor.StatusPass, Message: machine}
	arch := processors[machine]
	switch {
	case arch != "" && arch == want:
	case arch != "amd64" && arch != "arm64":
		check.Status, check.Message = doctor.StatusFail, fmt.Sprintf("processor type %q is not supported", machine)
		check.Hint = "Use a server with an x86-64 or ARM64 processor."
	case want == "":
	default:
		check.Status, check.Message = doctor.StatusFail, fmt.Sprintf("the server is %s, but XRAYKEEPER_AGENT_GOARCH asks for programs for %s", machine, want)
		check.Hint = "Remove `XRAYKEEPER_AGENT_GOARCH` and `XRAYKEEPER_TELEGRAM_BOT_GOARCH`: the programs then follow the processor of the server."
	}
	return check
}

func (f facts) memory() doctor.Check {
	check := doctor.Check{ID: CheckMemory, Name: "Memory", Status: doctor.StatusPass}
	free, ok := f.number("MemAvailable")
	if !ok {
		check.Status, check.Message = doctor.StatusSkip, "the free memory could not be read"
		return check
	}
	swap, _ := f.number("SwapFree")
	free += swap
	check.Message = size(free) + " free, swap included"
	if total, ok := f.number("MemTotal"); ok {
		check.Details = []string{"memory=" + size(total), "free_swap=" + size(swap)}
	}
	fail, warn := int64(memoryFail), int64(memoryWarn)
	if f.installed() {
		fail, warn = 0, memoryWarnInstalled
	}
	switch {
	case free < fail:
		check.Status = doctor.StatusFail
		check.Message += "; the installation needs " + size(fail)
	case free < warn:
		check.Status = doctor.StatusWarn
		check.Message += fmt.Sprintf("; less than %s is little", size(warn))
	}
	if check.Status != doctor.StatusPass {
		check.Hint = "Stop programs that you do not need, add a swap file or choose a server with 1 GB of memory."
	}
	return check
}

func (f facts) disk() doctor.Check {
	check := doctor.Check{ID: CheckDisk, Name: "Disk space", Status: doctor.StatusPass}
	least, where := int64(-1), ""
	for dir, free := range f.disks {
		check.Details = append(check.Details, fmt.Sprintf("%s free=%s", dir, size(free)))
		if least < 0 || free < least || (free == least && dir < where) {
			least, where = free, dir
		}
	}
	slices.Sort(check.Details)
	if least < 0 {
		check.Status, check.Message = doctor.StatusSkip, "the free disk space could not be read"
		return check
	}
	check.Message = fmt.Sprintf("%s free in %s", size(least), where)
	fail, warn := int64(diskFailNoDocker), int64(diskWarn)
	switch {
	case f.installed():
		fail, warn = diskFailInstalled, diskWarnInstalled
	case f.one["DOCKER"] == "1":
		fail = diskFailDocker
	}
	switch {
	case least < fail:
		check.Status = doctor.StatusFail
		check.Message += "; at least " + size(fail) + " is needed"
	case least < warn:
		check.Status = doctor.StatusWarn
		check.Message += fmt.Sprintf("; less than %s leaves little room for logs, snapshots and updates", size(warn))
	}
	if check.Status != doctor.StatusPass {
		check.Hint = "Remove files that you do not need, or give the server a larger disk. `sudo du -xh / | sort -h | tail` shows the largest folders."
	}
	return check
}

func (f facts) docker() doctor.Check {
	check := doctor.Check{ID: CheckDocker, Name: "Docker", Status: doctor.StatusPass}
	switch {
	case f.one["DOCKER"] != "1" && f.one["APT"] == "1":
		check.Message = "not installed yet; `xraykeeper server init` installs it"
	case f.one["DOCKER"] != "1":
		check.Status, check.Message = doctor.StatusFail, "not installed, and there is no apt-get to install it"
		check.Hint = "Install Docker Engine and its compose plugin on the server."
	case !f.hasRoot():
		check.Status, check.Message = doctor.StatusSkip, "installed; its state cannot be read without administrator rights"
	case f.one["DAEMON"] != "1":
		check.Status, check.Message = doctor.StatusFail, "installed, but it does not answer"
		check.Hint = "Start it on the server with `sudo systemctl enable --now docker`, then check `sudo docker info`."
	case f.one["COMPOSE"] != "1" && f.one["APT"] != "1":
		check.Status, check.Message = doctor.StatusFail, "the compose plugin is missing, and there is no apt-get to install it"
		check.Hint = "Install the Docker compose plugin on the server."
	case f.one["COMPOSE"] != "1":
		check.Status, check.Message = doctor.StatusWarn, "the compose plugin is missing; `xraykeeper server init` tries to install it"
		check.Hint = "The package `docker-compose-plugin` comes from Docker's own repository. If the installation stops at it, remove the Docker packages of the system and let `xraykeeper server init` install Docker."
	default:
		check.Message = "installed and running"
	}
	return check
}

func (f facts) tools() doctor.Check {
	check := doctor.Check{ID: CheckTools, Name: "System programs", Status: doctor.StatusPass, Message: "all found"}
	missing := slices.Clone(f.missing)
	if f.one["DOCKER"] != "1" {
		// The installation of Docker brings curl.
		missing = slices.DeleteFunc(missing, func(name string) bool { return name == "curl" })
	}
	if len(missing) > 0 {
		check.Status, check.Message = doctor.StatusFail, "missing: "+strings.Join(missing, ", ")
		check.Hint = "Install them on the server, for example with `sudo apt-get install curl util-linux coreutils tar`."
	}
	return check
}

// publishedPort finds the server's side of a mapping in the Ports column of docker ps.
var publishedPort = regexp.MustCompile(`:(\d+)(?:-(\d+))?->[\d-]+/(tcp|udp)`)

func (c container) publishes(port Port) bool {
	for _, m := range publishedPort.FindAllStringSubmatch(c.ports, -1) {
		first, _ := strconv.Atoi(m[1])
		last := first
		if m[2] != "" {
			last, _ = strconv.Atoi(m[2])
		}
		if m[3] == port.network() && port.Number >= first && port.Number <= last {
			return true
		}
	}
	return false
}

func (f facts) port(port Port) doctor.Check {
	check := doctor.Check{ID: PortID(port.Number), Name: fmt.Sprintf("Port %d", port.Number), Status: doctor.StatusPass, Message: "free"}
	if port.UDP {
		check.ID, check.Name = check.ID+"_udp", check.Name+"/udp"
	}
	if !f.tables[port.network()] {
		check.Status, check.Message = doctor.StatusSkip, "the open ports could not be read"
		return check
	}
	busy := slices.DeleteFunc(slices.Clone(f.listeners), func(l listener) bool {
		address := l.address.Addr()
		return l.network != port.network() || int(l.address.Port()) != port.Number || port.Loopback && !address.IsUnspecified() && address != netip.AddrFrom4([4]byte{127, 0, 0, 1})
	})
	if len(busy) == 0 {
		return check
	}
	for _, c := range f.containers {
		if !c.publishes(port) {
			continue
		}
		if c.ours {
			check.Message = "used by XrayKeeper itself"
			return check
		}
		check.Status, check.Message = doctor.StatusFail, "used by the Docker container "+c.name
		check.Hint = fmt.Sprintf("Stop it with `sudo docker stop %s` or publish it on another port. %s", c.name, port.Hint)
		return check
	}
	if !f.hasRoot() {
		check.Status, check.Message = doctor.StatusSkip, "in use; the program cannot be read without administrator rights"
		return check
	}
	owner := "another program"
	for _, l := range busy {
		if name := f.owners[l.inode]; name != "" {
			owner = name
			break
		}
	}
	check.Status, check.Message = doctor.StatusFail, "used by "+owner
	check.Hint = fmt.Sprintf("Move this program to another port or stop it; `sudo systemctl disable --now <service>` stops a service for good. %s", port.Hint)
	check.Hint = strings.TrimSpace(check.Hint)
	return check
}

func (f facts) clock(before, after time.Time) doctor.Check {
	check := doctor.Check{ID: CheckClock, Name: "Clock", Status: doctor.StatusPass, Message: "matches this computer"}
	seconds, ok := f.number("TIME")
	if !ok {
		check.Status, check.Message = doctor.StatusSkip, "the time of the server could not be read"
		return check
	}
	// The call itself takes time, so only a clock outside of it is wrong.
	var difference time.Duration
	direction := "behind"
	switch server := time.Unix(seconds, 0); {
	case server.Before(before.Truncate(time.Second)):
		difference = before.Sub(server)
	case server.After(after):
		difference, direction = server.Sub(after), "ahead of"
	}
	difference = difference.Round(time.Second)
	if difference <= clockWarn {
		return check
	}
	check.Status = doctor.StatusWarn
	if difference > clockFail {
		check.Status = doctor.StatusFail
	}
	check.Message = fmt.Sprintf("the server is %s %s this computer", difference, direction)
	check.Hint = "Make sure that the clock of this computer is right, then run `sudo timedatectl set-ntp true` on the server. TLS certificates, setup codes and access end dates need the right time."
	return check
}

// size prints KiB as MiB or GiB.
func size(kib int64) string {
	if kib >= 1024*mib {
		return strconv.FormatFloat(float64(kib)/(1024*mib), 'f', 1, 64) + " GiB"
	}
	return fmt.Sprintf("%d MiB", kib/mib)
}
