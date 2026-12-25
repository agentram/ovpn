package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"xraykeeper/internal/progress"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/ssh/sshtest"
)

// installLocalHost makes ssh run commands in a local shell, and curl append its URL and
// body to the returned log. curl answers from the given statuses in turn, then 200.
func installLocalHost(t *testing.T, statuses string) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	for name, body := range map[string]string{
		"ssh":  "#!/bin/sh\nfor a in \"$@\"; do last=$a; done\nexec sh -c \"$last\"\n",
		"sudo": "#!/bin/sh\nexit 0\n",
		"curl": `#!/bin/sh
for a in "$@"; do last=$a; done
printf '%s %s\n' "$last" "$(cat)" >> '` + log + `'
n=$(grep -c . '` + log + `')
status=$(printf '%s' '` + statuses + `' | cut -d' ' -f"$n")
if [ "$status" = down ]; then echo 'curl: (7) Failed to connect to 127.0.0.1 port 19000' >&2; exit 7; fi
printf '{"n":%s}\nXRAYKEEPER_HTTP_STATUS:%s' "$n" "${status:-200}"
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func TestAgentCallsRunInOrderAndStopAtTheFirstFailure(t *testing.T) {
	clearTelegramSetupEnv(t)
	calls := []agentPost{
		{"/a", map[string]string{"uuid": "it's $HOME `id`"}},
		{"/b", map[string]string{"uuid": "two"}},
		{"/c", map[string]string{"uuid": "three"}},
	}
	for _, tc := range []struct {
		name, statuses string
		done, sent     int
		want           string
	}{
		{"all", "200 204 200", 3, 3, ""},
		{"refused", "200 500 200", 1, 2, "/b on 203.0.113.5 returned 500"},
		{"token", "401 200 200", 0, 1, "re-sync XRAYKEEPER_AGENT_TOKEN"},
		{"unreachable", "200 down 200", 1, 2, "127.0.0.1 port 19000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := installLocalHost(t, tc.statuses)
			app := newTestAppWithServer(t, false)
			srv, err := app.store.GetServerByName(app.ctx, "main")
			if err != nil {
				t.Fatal(err)
			}
			srv.Host = "203.0.113.5"
			done, err := app.postRemoteAgentAll(*srv, calls...)
			if done != tc.done || (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("done %d, err %v", done, err)
			}
			raw, _ := os.ReadFile(log)
			lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
			if len(lines) != tc.sent || !strings.HasSuffix(lines[0], `/a {"uuid":"it's $HOME `+"`id`"+`"}`) {
				t.Fatalf("calls: %q", lines)
			}
		})
	}
}

func TestReadOnlyChecksShareOneConnectionAndKeepTheirOrder(t *testing.T) {
	log := sshtest.Install(t)
	run := func(ctx context.Context) (results []int, peak int32) {
		var active, max atomic.Int32
		checks := make([]func() int, 9)
		for i := range checks {
			checks[i] = func() int {
				if n := active.Add(1); n > max.Load() {
					max.Store(n)
				}
				defer active.Add(-1)
				time.Sleep(10 * time.Millisecond)
				if _, err := (&ssh.Runner{}).Exec(ctx, ssh.Config{Host: "203.0.113.5"}, "true"); err != nil {
					t.Error(err)
				}
				return i
			}
		}
		return runReadOnly(ctx, checks), max.Load()
	}

	mux := ssh.NewMux()
	defer mux.Close()
	ctx := ssh.WithMux(context.Background(), mux)
	if _, err := (&ssh.Runner{}).Exec(ctx, ssh.Config{Host: "203.0.113.5"}, "true"); err != nil {
		t.Fatal(err)
	}
	results, peak := run(ctx)
	if got := sshtest.Count(t, log, "handshake"); got != 1 || peak < 2 || peak > maxParallelChecks {
		t.Fatalf("handshakes %d, at the same time %d", got, peak)
	}
	for i, got := range results {
		if got != i {
			t.Fatalf("order: %v", results)
		}
	}
	// Without a shared connection every check logs in, so they must not do it at once.
	if _, peak := run(context.Background()); peak != 1 {
		t.Fatalf("%d logins at the same time", peak)
	}
}

func TestLargeAgentCallsAreNotBatched(t *testing.T) {
	clearTelegramSetupEnv(t)
	installLocalHost(t, "200")
	app := newTestAppWithServer(t, false)
	srv, err := app.store.GetServerByName(app.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	half := map[string]string{"x": strings.Repeat("a", maxBatchCommand/2)}
	log := sshtest.Install(t)
	if done, err := app.postRemoteAgentAll(*srv, agentPost{"/a", half}, agentPost{"/b", half}); err != nil || done != 2 {
		t.Fatalf("done %d, %v", done, err)
	}
	if got := sshtest.Count(t, log, "session"); got != 2 {
		t.Fatalf("%d sessions for a batch that is too large for one", got)
	}
}

func TestPolicySyncRetriesOnlyWhatTheBatchDidNotFinish(t *testing.T) {
	clearTelegramSetupEnv(t)
	for name, tc := range map[string]struct {
		statuses string
		paths    []string
		retried  string
	}{
		"all in one session": {"200 200", []string{"/users/sync", "/quota/sync"}, ""},
		"quota call fails":   {"200 500 200", []string{"/users/sync", "/quota/sync", "/quota/sync"}, "policy.quota"},
		"users call fails":   {"500 200 200", []string{"/users/sync", "/users/sync", "/quota/sync"}, "policy.users"},
	} {
		t.Run(name, func(t *testing.T) {
			log := installLocalHost(t, tc.statuses)
			app := newTestAppWithServer(t, false)
			app.sleepHook = func(time.Duration) {}
			srv, err := app.store.GetServerByName(app.ctx, "main")
			if err != nil {
				t.Fatal(err)
			}
			var retried []string
			app.ctx = progress.With(app.ctx, func(e progress.Event) {
				if e.State == progress.Retrying {
					retried = append(retried, e.Step)
				}
			})
			if err := app.syncPolicies(*srv); err != nil {
				t.Fatal(err)
			}
			raw, _ := os.ReadFile(log)
			var paths []string
			for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
				url, _, _ := strings.Cut(line, " ")
				paths = append(paths, url[strings.LastIndex(url[:strings.LastIndex(url, "/")], "/"):])
			}
			if strings.Join(paths, " ") != strings.Join(tc.paths, " ") || strings.Join(retried, " ") != tc.retried {
				t.Fatalf("calls %v, retried %v", paths, retried)
			}
		})
	}
}
