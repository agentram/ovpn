package preflight

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/doctor"
)

var now = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// server is the output of the script on a clean server that can take the installation.
func server(changes map[string]string, extra ...string) string {
	values := map[string]string{
		"TIME": fmt.Sprint(now.Unix()), "ACCESS": "root", "KERNEL": "Linux", "MACHINE": "x86_64",
		"OS_ID": "debian", "OS_VERSION": "12", "OS_NAME": "Debian GNU/Linux 12 (bookworm)", "APT": "1",
		"MemTotal": "1000000", "MemAvailable": "800000", "SwapFree": "0", "END": "1",
	}
	for key, value := range changes {
		values[key] = value
	}
	out := "Welcome to this server\nMISSING=curl\nLISTENERS=tcp\nLISTENERS=tcp6\n"
	if _, ok := changes["DISK"]; !ok {
		out += "DISK=/var/lib|9000000\nDISK=/opt|9000000\n"
	}
	for key, value := range values {
		if value != "" {
			out += key + "=" + value + "\n"
		}
	}
	return out + strings.Join(extra, "\n")
}

var ports = []Port{{Number: 443, Hint: "port hint"}, {Number: 13180}, {Number: 19000, Loopback: true}}

func check(t *testing.T, output, id string) doctor.Check {
	t.Helper()
	for _, c := range Checks(Facts{Output: output, Before: now, After: now.Add(time.Second)}, Target{Ports: ports, Arch: "amd64"}) {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("no check %q", id)
	return doctor.Check{}
}

func TestChecksPassOnACleanServer(t *testing.T) {
	checks := Checks(Facts{Output: server(nil), Before: now, After: now.Add(time.Second)}, Target{Ports: ports, Arch: "amd64"})
	var ids []string
	for _, c := range checks {
		ids = append(ids, c.ID)
		if c.Status != doctor.StatusPass {
			t.Errorf("%s: %s %s", c.ID, c.Status, c.Message)
		}
	}
	// Clients address the checks by these names.
	if got := strings.Join(ids, " "); got != "access system architecture memory disk docker tools port_443 port_13180 port_19000 clock" {
		t.Fatal(got)
	}
}

func TestChecksJudgeOneProblem(t *testing.T) {
	const ours = "DOCKER=1\nCOMPOSE=1\nDAEMON=1\nCONTAINER=xraykeeper-xray|xraykeeper|0.0.0.0:443->443/tcp, [::]:443->443/tcp, 0.0.0.0:13179-13180->13179-13180/tcp\nCONTAINER=xraykeeper-agent|xraykeeper|127.0.0.1:19000->9090/tcp"
	const listen443 = "LISTEN=00000000:01BB 500"
	for name, tc := range map[string]struct {
		output, id string
		status     doctor.Status
		message    string
	}{
		"password for sudo": {server(map[string]string{"ACCESS": "sudo_refused"}), CheckAccess, doctor.StatusFail, "password"},
		"no sudo":           {server(map[string]string{"ACCESS": "no_sudo"}), CheckAccess, doctor.StatusFail, "no sudo program"},
		"sudo refuses root": {server(map[string]string{"ACCESS": "root_sudo_refused"}), CheckAccess, doctor.StatusFail, "root may not use it"},
		"sudo":              {server(map[string]string{"ACCESS": "sudo"}), CheckAccess, doctor.StatusPass, ""},

		"new Ubuntu":        {server(map[string]string{"OS_ID": "ubuntu", "OS_VERSION": "26.04"}), CheckSystem, doctor.StatusPass, ""},
		"old Ubuntu":        {server(map[string]string{"OS_ID": "ubuntu", "OS_VERSION": "20.04"}), CheckSystem, doctor.StatusWarn, "not tested"},
		"Debian testing":    {server(map[string]string{"OS_VERSION": ""}), CheckSystem, doctor.StatusWarn, "not tested"},
		"derived system":    {server(map[string]string{"OS_ID": "raspbian"}), CheckSystem, doctor.StatusWarn, "not tested"},
		"no apt":            {server(map[string]string{"OS_ID": "alpine", "OS_NAME": "Alpine Linux", "APT": ""}), CheckSystem, doctor.StatusFail, "no apt-get"},
		"no apt but Docker": {server(map[string]string{"OS_ID": "fedora", "APT": ""}, ours), CheckSystem, doctor.StatusWarn, "not tested"},
		"not Linux":         {server(map[string]string{"KERNEL": "FreeBSD"}), CheckSystem, doctor.StatusFail, "does not run Linux"},

		"ARM server, x86 programs": {server(map[string]string{"MACHINE": "aarch64"}), CheckCPU, doctor.StatusFail, "amd64"},
		"unsupported processor":    {server(map[string]string{"MACHINE": "mips"}), CheckCPU, doctor.StatusFail, "not supported"},

		"memory for a while":        {server(map[string]string{"MemAvailable": "300000"}), CheckMemory, doctor.StatusWarn, "is little"},
		"no memory":                 {server(map[string]string{"MemAvailable": "100000"}), CheckMemory, doctor.StatusFail, "needs 150 MiB"},
		"swap helps":                {server(map[string]string{"MemAvailable": "100000", "SwapFree": "900000"}), CheckMemory, doctor.StatusPass, ""},
		"memory used by XrayKeeper": {server(map[string]string{"MemAvailable": "120000"}, ours), CheckMemory, doctor.StatusPass, ""},
		"unknown memory":            {server(map[string]string{"MemAvailable": ""}), CheckMemory, doctor.StatusSkip, ""},
		"no disk":                   {server(map[string]string{"DISK": "/var/lib|900000"}), CheckDisk, doctor.StatusFail, "878 MiB free in /var/lib; at least 1.0 GiB"},
		"Docker is there":           {server(map[string]string{"DISK": "/opt|900000", "DOCKER": "1"}), CheckDisk, doctor.StatusWarn, "3.0 GiB"},
		"disk used by XrayKeeper":   {server(map[string]string{"DISK": "/opt|1100000"}, ours), CheckDisk, doctor.StatusPass, ""},
		"disk filled by XrayKeeper": {server(map[string]string{"DISK": "/opt|100000"}, ours), CheckDisk, doctor.StatusFail, "150 MiB"},
		"smallest disk decides":     {server(map[string]string{"DISK": "/opt|1000"}, "DISK=/var/lib|9000000"), CheckDisk, doctor.StatusFail, "/opt"},
		"Docker does not answer":    {server(map[string]string{"DOCKER": "1", "COMPOSE": "1"}), CheckDocker, doctor.StatusFail, "does not answer"},
		"no compose":                {server(map[string]string{"DOCKER": "1", "DAEMON": "1"}), CheckDocker, doctor.StatusWarn, "compose"},
		"Docker not visible":        {server(map[string]string{"DOCKER": "1", "ACCESS": "no_sudo"}), CheckDocker, doctor.StatusSkip, ""},

		"curl with Docker": {server(nil, ours), CheckTools, doctor.StatusFail, "missing: curl"},
		"no flock":         {server(nil, "MISSING=flock"), CheckTools, doctor.StatusFail, "missing: flock"},

		"program on 443":     {server(nil, listen443, "OWNER=500 812 nginx"), "port_443", doctor.StatusFail, "used by nginx (process 812)"},
		"program on IPv6":    {server(nil, "LISTEN=00000000000000000000000001000000:01BB 7", "OWNER=7 9 caddy"), "port_443", doctor.StatusFail, "caddy"},
		"unknown program":    {server(nil, listen443), "port_443", doctor.StatusFail, "another program"},
		"other container":    {server(nil, listen443, "OWNER=500 9 docker-proxy", "CONTAINER=web|site|0.0.0.0:443->8443/tcp"), "port_443", doctor.StatusFail, "container web"},
		"our container":      {server(nil, listen443, "OWNER=500 9 docker-proxy", ours), "port_443", doctor.StatusPass, "XrayKeeper itself"},
		"our range":          {server(nil, "LISTEN=00000000:337C 5", ours), "port_13180", doctor.StatusPass, "XrayKeeper itself"},
		"container port":     {server(nil, listen443, "CONTAINER=web|site|0.0.0.0:8443->443/tcp"), "port_443", doctor.StatusFail, "another program"},
		"owner not readable": {server(map[string]string{"ACCESS": "no_sudo"}, listen443), "port_443", doctor.StatusSkip, "in use"},
		"local port, same":   {server(nil, "LISTEN=0100007F:4A38 5", "OWNER=5 6 node"), "port_19000", doctor.StatusFail, "node"},
		"local port, all":    {server(nil, "LISTEN=00000000000000000000000000000000:4A38 5"), "port_19000", doctor.StatusFail, ""},
		"local port, other":  {server(nil, "LISTEN=010200C0:4A38 5"), "port_19000", doctor.StatusPass, "free"},
		"terminal codes":     {server(nil, listen443, "OWNER=500 812 a\x1b[31mb"), "port_443", doctor.StatusFail, "used by a[31mb (process 812)"},

		"small difference": {server(map[string]string{"TIME": fmt.Sprint(now.Unix() - 60)}), CheckClock, doctor.StatusPass, ""},
		"clock behind":     {server(map[string]string{"TIME": fmt.Sprint(now.Unix() - 300)}), CheckClock, doctor.StatusWarn, "5m0s behind"},
		"clock ahead":      {server(map[string]string{"TIME": fmt.Sprint(now.Unix() + 7201)}), CheckClock, doctor.StatusFail, "2h0m0s ahead of"},
	} {
		t.Run(name, func(t *testing.T) {
			got := check(t, tc.output, tc.id)
			if got.Status != tc.status || !strings.Contains(got.Message, tc.message) {
				t.Fatalf("%s %q, want %s %q", got.Status, got.Message, tc.status, tc.message)
			}
			if (got.Status == doctor.StatusFail || got.Status == doctor.StatusWarn) && got.Hint == "" {
				t.Fatal("the result does not say what to do")
			}
		})
	}
}

func TestUDPPortIsSeparateFromTCP(t *testing.T) {
	both := []Port{{Number: 443}, {Number: 443, UDP: true}}
	for name, tc := range map[string]struct {
		output     string
		tcp, udp   doctor.Status
		udpMessage string
	}{
		"free":            {"LISTENERS=udp", doctor.StatusPass, doctor.StatusPass, "free"},
		"web server":      {"LISTENERS=udp\nLISTEN=00000000:01BB 5 udp\nOWNER=5 8 caddy", doctor.StatusPass, doctor.StatusFail, "caddy"},
		"only TCP busy":   {"LISTENERS=udp\nLISTEN=00000000:01BB 5\nOWNER=5 8 nginx", doctor.StatusFail, doctor.StatusPass, "free"},
		"our TCP only":    {"LISTENERS=udp\nLISTEN=00000000:01BB 5 udp\nCONTAINER=xraykeeper-xray|xraykeeper|0.0.0.0:443->443/tcp", doctor.StatusPass, doctor.StatusFail, "another program"},
		"our UDP":         {"LISTENERS=udp\nLISTEN=00000000:01BB 5 udp\nCONTAINER=xraykeeper-xray|xraykeeper|0.0.0.0:443->443/tcp, 0.0.0.0:443->443/udp", doctor.StatusPass, doctor.StatusPass, "itself"},
		"no table of UDP": {"", doctor.StatusPass, doctor.StatusSkip, "could not be read"},
	} {
		t.Run(name, func(t *testing.T) {
			got := map[string]doctor.Check{}
			for _, c := range Checks(Facts{Output: server(nil, tc.output), Before: now, After: now.Add(time.Second)}, Target{Ports: both}) {
				got[c.ID] = c
			}
			if c := got["port_443"]; c.Status != tc.tcp {
				t.Errorf("TCP: %s %s", c.Status, c.Message)
			}
			if c := got["port_443_udp"]; c.Status != tc.udp || !strings.Contains(c.Message, tc.udpMessage) || c.Name != "Port 443/udp" {
				t.Errorf("UDP: %s %s %s", c.Name, c.Status, c.Message)
			}
		})
	}
}

func TestChecksRefuseAnUnfinishedScript(t *testing.T) {
	checks := Checks(Facts{Output: server(map[string]string{"END": ""})}, Target{Ports: ports})
	if len(checks) != 1 || checks[0].Status != doctor.StatusFail || checks[0].Hint == "" {
		t.Fatalf("%+v", checks)
	}
}

// The script runs here as it does on a server. A machine without /proc only shows that it ends.
func TestScriptRunsInAPlainShell(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "sudo"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	socket, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	udp := socket.LocalAddr().(*net.UDPAddr).Port
	cmd := exec.Command("sh", "-c", Script([]Port{{Number: port}, {Number: 1}, {Number: udp, UDP: true}}))
	cmd.Env = []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")}
	facts := Facts{Before: time.Now()}
	out, err := cmd.Output()
	facts.Output, facts.After = string(out), time.Now()
	if err != nil {
		t.Fatal(err)
	}
	f, ok := parse(facts.Output)
	if !ok || f.one["ACCESS"] == "" || f.one["MACHINE"] == "" || len(f.disks) == 0 {
		t.Fatalf("incomplete output:\n%s", out)
	}
	if c := f.clock(facts.Before, facts.After); c.Status != doctor.StatusPass {
		t.Fatalf("clock: %+v", c)
	}
	if runtime.GOOS != "linux" {
		return
	}
	if len(f.listeners) != 2 || int(f.listeners[0].address.Port()) != port || f.listeners[0].address.Addr().String() != "127.0.0.1" ||
		int(f.listeners[1].address.Port()) != udp || f.listeners[1].network != "udp" {
		t.Fatalf("listeners: %+v", f.listeners)
	}
}

// Everything the script runs only reads. A new command must be looked at before it gets here.
func TestScriptWritesNothing(t *testing.T) {
	text := Script(ports)
	for _, bad := range []string{"mktemp", "mkdir", "touch ", "tee ", "apt-get ", "install ", "rm ", "mv ", "chmod", "systemctl", "docker run", "docker pull"} {
		if strings.Contains(text, bad) {
			t.Errorf("the script contains %q", bad)
		}
	}
	for _, part := range strings.Split(text, ">")[1:] {
		target := strings.TrimSpace(part)
		if !strings.HasPrefix(target, "/dev/null") && !strings.HasPrefix(target, "&1") && !strings.HasPrefix(target, "&2") {
			t.Errorf("the script writes to %.30q", target)
		}
	}
}
