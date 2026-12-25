package backup

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/deploy"
	"xraykeeper/internal/model"
	"xraykeeper/internal/ssh"
)

var retentionNow = time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

// made builds the archives that each entry "<reason> <how long ago> [x<count>]" describes. The
// copies of one entry are a minute apart, the first is the newest.
func made(t *testing.T, entries ...string) []Archive {
	t.Helper()
	var out []Archive
	for _, entry := range entries {
		var reason, age string
		count := 1
		if n, _ := fmt.Sscanf(entry, "%s %s x%d", &reason, &age, &count); n < 2 {
			t.Fatal("bad entry", entry)
		}
		ago, err := time.ParseDuration(age)
		if err != nil {
			t.Fatal(err)
		}
		if reason == "unknown" {
			reason = ""
		}
		for i := range count {
			out = append(out, Archive{Path: fmt.Sprintf("%s@%s#%d", reason, age, i+1), Reason: Reason(reason), Created: retentionNow.Add(-ago - time.Duration(i)*time.Minute)})
		}
	}
	return out
}

func TestExpiredBackups(t *testing.T) {
	for name, test := range map[string]struct {
		archives []string
		keep     []string
		want     []string
	}{
		"nothing to remove":                    {archives: []string{"user 1h x7", "update 2h x7"}},
		"user changes leave the update":        {archives: []string{"user 1h x9", "update 200h", "deploy 201h"}, want: []string{"user@1h#8", "user@1h#9"}},
		"a restart counts as everyday work":    {archives: []string{"service 1h x4", "user 2h x5", "deploy 200h"}, want: []string{"user@2h#4", "user@2h#5"}},
		"the last update outlives other kinds": {archives: []string{"manual 1h x5", "deploy 2h x4", "update 200h", "update 201h"}, want: []string{"deploy@2h#3", "deploy@2h#4", "update@201h#1"}},
		// 12:00 today: 12h01m ago is yesterday, and 156h ago is the first minute of the seventh day.
		"one of each day for a week": {
			archives: []string{"user 1h x7", "user 12h1m x2", "user 36h1m x2", "user 60h1m", "user 84h1m", "user 108h1m", "user 132h1m x2", "user 156h1m"},
			want:     []string{"user@12h1m#2", "user@36h1m#2", "user@132h1m#2", "user@156h1m#1"},
		},
		"a day needs only one of any kind": {archives: []string{"user 1h x7", "update 25h", "user 26h"}, want: []string{"user@26h#1"}},
		"a backup without a reason counts as an update": {
			archives: []string{"user 1h x7", "unknown 200h x7", "user 300h"}, want: []string{"user@300h#1"},
		},
		"backups without a reason do not stay for ever": {archives: []string{"deploy 1h x7", "unknown 200h x7"}, want: []string{
			"@200h#1", "@200h#2", "@200h#3", "@200h#4", "@200h#5", "@200h#6", "@200h#7"}},
		"a reason of a later version is not everyday": {archives: []string{"user 1h x7", "rotation 200h"}},
		"the new archive and the restored one stay": {
			archives: []string{"user 1h x7", "user 300h", "user 301h", "restore 302h"}, keep: []string{"user@301h#1"}, want: []string{"user@300h#1"},
		},
		"a clock that was ahead does not keep more": {archives: []string{"user -48h x7", "user -72h x7", "user 200h"}, want: []string{
			"user@-48h#1", "user@-48h#2", "user@-48h#3", "user@-48h#4", "user@-48h#5", "user@-48h#6", "user@-48h#7", "user@200h#1"}},
	} {
		t.Run(name, func(t *testing.T) {
			archives := made(t, test.archives...)
			var got []string
			for _, archive := range expired(archives, retentionNow, test.keep...) {
				got = append(got, archive.Path)
			}
			slices.Sort(got)
			slices.Sort(test.want)
			if !slices.Equal(got, test.want) {
				t.Fatalf("removed %q, want %q", got, test.want)
			}
		})
	}
}

func TestBackupsAreBounded(t *testing.T) {
	// A month of steady work: many user changes and restarts, a few deploys, updates by the week.
	var archives []Archive
	most := 0
	for hour := range 24 * 30 {
		now := retentionNow.Add(time.Duration(hour) * time.Hour)
		reasons := []Reason{ReasonUser, ReasonUser, ReasonService}
		if hour%5 == 0 {
			reasons = append(reasons, ReasonDeploy, ReasonManual)
		}
		if hour%(24*7) == 0 {
			reasons = append(reasons, ReasonUpdate)
		}
		for i, reason := range reasons {
			made := Archive{Path: fmt.Sprintf("%d-%d", hour, i), Reason: reason, Created: now.Add(time.Duration(i) * time.Minute)}
			archives = append(archives, made)
			old := expired(archives, now, made.Path)
			archives = slices.DeleteFunc(archives, func(a Archive) bool { return slices.Contains(old, a) })
			most = max(most, len(archives))
		}
		updates := 0
		for _, archive := range archives {
			if archive.Reason == ReasonUpdate {
				updates++
			}
		}
		if updates == 0 {
			t.Fatalf("hour %d: no backup from before the last update", hour)
		}
	}
	if most > 21 {
		t.Fatalf("%d archives, the guide says at most 21", most)
	}
}

func TestLocalBackupsAreListedAndPrunedByReason(t *testing.T) {
	data := t.TempDir()
	dir := filepath.Join(data, "backups")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// The names of earlier versions, with and without fractions of a second.
	old := []string{write("xraykeeper-local-20250101T000001.tgz"), write("xraykeeper-local-20250102T000001.000000002.tgz")}
	update := write("xraykeeper-update-20250103T000001.000000000.tgz")
	other := []string{write("notes.txt"), write("xraykeeper-local-copy.tgz"), write("my-xraykeeper-user-20250103T000001.tgz")}
	for range 9 {
		if _, _, err := LocalBackup(data, dir, ReasonUser); err != nil {
			t.Fatal(err)
		}
	}
	archives, err := ListLocal(dir)
	if err != nil {
		t.Fatal(err)
	}
	var reasons []Reason
	for _, archive := range archives {
		reasons = append(reasons, archive.Reason)
		if archive.Size == 0 {
			t.Errorf("%s has no size", archive.Path)
		}
	}
	want := append(slices.Repeat([]Reason{ReasonUser}, 7), ReasonUpdate, ReasonUnknown, ReasonUnknown)
	if !slices.Equal(reasons, want) {
		t.Fatalf("listed %q, want %q", reasons, want)
	}
	for _, path := range append(append(old, update), other...) {
		if _, err := os.Stat(path); err != nil {
			t.Error(err)
		}
	}
	if none, err := ListLocal(filepath.Join(data, "missing")); err != nil || len(none) != 0 {
		t.Fatalf("a workspace without backups: %v %v", none, err)
	}
}

func TestParseRemoteList(t *testing.T) {
	output := strings.Join([]string{
		"Container xray Started",
		"NOW 1781524800",
		"ARCHIVE 1781500000.1234567890 2048 /opt/xraykeeper-backups/main-20260615T050640.000000001.tgz",
		"ARCHIVE 1781510000.0000000000 1024 /opt/xraykeeper-backups/update.main-20260615T075320.000000001.tgz\r",
		"ARCHIVE 1781520000.5 10 /opt/xraykeeper-backups/user.main-20260615T104000.tgz",
		// Another server on the same host, files of the operator and names that need quoting.
		"ARCHIVE 1781520000.5 10 /opt/xraykeeper-backups/main-2-20260615T104000.tgz",
		"ARCHIVE 1781520000.5 10 /opt/xraykeeper-backups/user.main-2-20260615T104000.tgz",
		"ARCHIVE 1781520000.5 10 /opt/xraykeeper-backups/main-mine.tgz",
		"ARCHIVE 1781520000.5 10 /opt/xraykeeper-backups/main-20260615T104000.tgz;reboot.tgz",
		"ARCHIVE 1781520000.5 10 /opt/xraykeeper-backups/a b/main-20260615T104000.tgz",
		"ARCHIVE 1781520000.5 10 /etc/main-20260615T104000.tgz",
		"DRY-RUN ssh ARCHIVE 1 1 /opt/xraykeeper-backups/main-20260615T104000.tgz",
	}, "\n")
	archives, now := parseRemoteList(output, "main")
	if now.Unix() != 1781524800 || len(archives) != 3 {
		t.Fatalf("now %s, archives %+v", now, archives)
	}
	for i, want := range []Archive{
		{Path: "/opt/xraykeeper-backups/user.main-20260615T104000.tgz", Reason: ReasonUser, Size: 10},
		{Path: "/opt/xraykeeper-backups/update.main-20260615T075320.000000001.tgz", Reason: ReasonUpdate, Size: 1024},
		{Path: "/opt/xraykeeper-backups/main-20260615T050640.000000001.tgz", Reason: ReasonUnknown, Size: 2048},
	} {
		if got := archives[i]; got.Path != want.Path || got.Reason != want.Reason || got.Size != want.Size {
			t.Errorf("archive %d is %+v, want %+v", i, got, want)
		}
	}
}

func TestArchiveNamesRoundTrip(t *testing.T) {
	now := time.Date(2026, 6, 15, 1, 2, 3, 4, time.UTC)
	for _, reason := range []Reason{ReasonUpdate, ReasonDeploy, ReasonRestore, ReasonManual, ReasonServer, ReasonService, ReasonUser} {
		if reason.Label() == "" || reason.Label() == string(reason) {
			t.Errorf("reason %q has no description", reason)
		}
		for _, name := range []string{"main", "vpn.example.com", "a-20260101T000000", "сервер"} {
			server := archiveName(name, 3)
			path := deploy.RemoteBackupDir + "/" + remoteArchiveName(server, reason, now)
			if !safeArchivePath(path) {
				t.Errorf("%s cannot be restored", path)
			}
			archives, _ := parseRemoteList("ARCHIVE 1 1 "+path, server)
			if len(archives) != 1 || archives[0].Reason != reason {
				t.Errorf("%s is read as %+v", path, archives)
			}
			// Earlier versions remove by this pattern and must not reach the archive.
			if old, _ := filepath.Match(server+"-*.tgz", filepath.Base(path)); old {
				t.Errorf("an earlier version would remove %s", path)
			}
		}
		if old, _ := filepath.Match("xraykeeper-local-*.tgz", localArchiveName(reason, now)); old {
			t.Errorf("an earlier version would remove the local archive for %s", reason)
		}
	}
}

// fakeServer puts an ssh on PATH that logs each command and prints listing.
func fakeServer(t *testing.T, listing string) (log string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX shell")
	}
	dir := t.TempDir()
	log = filepath.Join(dir, "log")
	if err := os.WriteFile(filepath.Join(dir, "listing"), []byte(listing), 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nfor last in \"$@\"; do :; done\ncase \"$last\" in 'sudo rm'*) printf '%s\\n' \"$last\" >> '" + log + "'; [ ! -e '" + log + ".fail' ];; *) cat '" + filepath.Join(dir, "listing") + "';; esac\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(ssh.MultiplexEnv, "0")
	return log
}

func TestRemoteBackupAndRestoreRemoveOnlyExpiredArchives(t *testing.T) {
	ctx, server, cfg := context.Background(), model.Server{ID: 1, Name: "main"}, ssh.Config{Host: "192.0.2.1", User: "admin"}
	listing := fmt.Sprintf("NOW %d\n", retentionNow.Unix())
	add := func(prefix string, ago time.Duration) string {
		at := retentionNow.Add(-ago)
		path := fmt.Sprintf("/opt/xraykeeper-backups/%smain-%s.tgz", prefix, at.Format("20060102T150405"))
		listing += fmt.Sprintf("ARCHIVE %d.5 100 %s\n", at.Unix(), path)
		return path
	}
	for i := range 7 {
		add("user.", time.Duration(i)*time.Minute)
	}
	update := add("update.", 300*time.Hour)
	older := add("user.", 301*time.Hour)
	oldest := add("user.", 302*time.Hour)
	log := fakeServer(t, listing)

	removed := func() string {
		raw, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(log)
		return strings.TrimSpace(string(raw))
	}
	runner := &ssh.Runner{}
	path, err := RemoteBackup(ctx, runner, cfg, server, ReasonUser)
	if err != nil || !strings.HasPrefix(path, "/opt/xraykeeper-backups/user.main-") {
		t.Fatal(path, err)
	}
	if got, want := removed(), fmt.Sprintf("sudo rm -f -- %[1]s %[1]s.sha256 %[2]s %[2]s.sha256", older, oldest); got != want {
		t.Fatalf("removed %q, want %q", got, want)
	}
	// A restored archive stays for another try.
	if err := RemoteRestore(ctx, runner, cfg, server, oldest); err != nil {
		t.Fatal(err)
	}
	if got := removed(); strings.Contains(got, oldest) || strings.Contains(got, update) || !strings.Contains(got, older) {
		t.Fatalf("removed %q", got)
	}
	// The backup is good also when the old ones cannot be removed.
	if err := os.WriteFile(log+".fail", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := RemoteBackup(ctx, runner, cfg, server, ReasonUpdate); err != nil {
		t.Fatal(err)
	}
	archives, err := ListRemote(ctx, runner, cfg, server)
	if err != nil || len(archives) != 10 {
		t.Fatalf("%d archives: %v", len(archives), err)
	}
}
