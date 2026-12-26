package cli

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"xraykeeper/internal/model"
	"xraykeeper/internal/operations"
	"xraykeeper/internal/progress"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/ssh/sshtest"
)

// removeOverSlowLink removes a user through the real SSH runner against a fake link where
// a new connection costs handshake and every session costs rtt. It returns the elapsed
// time, the handshakes made and the step events.
func removeOverSlowLink(t *testing.T, multiplex bool) (time.Duration, int, []progress.Event) {
	t.Helper()
	clearTelegramSetupEnv(t)
	log := sshtest.Install(t)
	t.Setenv("FAKE_SSH_HANDSHAKE", "0.3")
	t.Setenv("FAKE_SSH_RTT", "0.02")
	if !multiplex {
		t.Setenv(ssh.MultiplexEnv, "off")
	}
	app := newTestAppWithServer(t, false)
	srv, err := app.store.GetServerByName(app.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	if err := app.store.AddUser(app.ctx, &model.User{ServerID: srv.ID, Username: "alice", UUID: "11111111-1111-1111-1111-111111111111", Email: "alice@global", Enabled: true, QuotaEnabled: true}); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var events []progress.Event
	mux := ssh.NewMux()
	defer mux.Close()
	app.ctx = ssh.WithMux(progress.With(app.ctx, func(e progress.Event) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, e)
	}), mux)

	start := time.Now()
	runUserCommand(t, app, "rm", "--username", "alice")
	elapsed := time.Since(start)
	if _, err := app.store.GetUser(app.ctx, srv.ID, "alice"); !isNotFoundErr(err) {
		t.Fatalf("alice not removed: %v", err)
	}
	return elapsed, sshtest.Count(t, log, "handshake"), events
}

func TestUserRemoveSharesOneSSHConnection(t *testing.T) {
	before, beforeHandshakes, _ := removeOverSlowLink(t, false)
	after, afterHandshakes, events := removeOverSlowLink(t, true)
	t.Logf("user rm over a 300 ms handshake link: %d handshakes in %v without reuse, %d in %v with reuse", beforeHandshakes, before.Round(time.Millisecond), afterHandshakes, after.Round(time.Millisecond))
	if afterHandshakes != 1 {
		t.Fatalf("handshakes with reuse: %d, want 1", afterHandshakes)
	}
	// Whose server it is, the record of the change, runtime remove, config install, both policies
	// together: one session each.
	if beforeHandshakes != 5 {
		t.Fatalf("handshakes without reuse: %d, want 5", beforeHandshakes)
	}
	if after >= before {
		t.Fatalf("reuse did not save time: %v >= %v", after, before)
	}

	want := []string{"runtime.user.remove", "config.persist", "policy.users", "policy.quota"}
	var finished []string
	for _, e := range events {
		if e.Server != "main" {
			t.Fatalf("event without server: %+v", e)
		}
		if e.State == progress.Succeeded {
			finished = append(finished, e.Step)
		}
		if e.State == progress.Failed {
			t.Fatalf("step failed: %+v", e)
		}
	}
	if len(finished) != len(want) {
		t.Fatalf("finished steps %v, want %v", finished, want)
	}
	for i := range want {
		if finished[i] != want[i] {
			t.Fatalf("finished steps %v, want %v", finished, want)
		}
	}
}

func TestPolicySyncReportsRetries(t *testing.T) {
	clearTelegramSetupEnv(t)
	app := newTestAppWithServer(t, false)
	app.sleepHook = func(time.Duration) {}
	calls := 0
	app.remoteHTTPHook = func(model.Server, string, string, any) ([]byte, error) {
		calls++
		if calls == 1 {
			return nil, context.DeadlineExceeded
		}
		return []byte(`{}`), nil
	}
	var events []progress.Event
	app.ctx = progress.With(app.ctx, func(e progress.Event) { events = append(events, e) })
	srv, err := app.store.GetServerByName(app.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	if err := app.syncPolicies(*srv); err != nil {
		t.Fatal(err)
	}
	if len(events) != 5 || events[1].State != progress.Retrying || events[1].Attempt != 1 || events[2].State != progress.Succeeded {
		t.Fatalf("unexpected events %+v", events)
	}
}

func TestRootUserRemoveReportsStepsAndSharesOneConnection(t *testing.T) {
	clearTelegramSetupEnv(t)
	log := sshtest.Install(t)
	dataDir := seedRootDataDir(t)
	_, stderr, err := captureStdoutStderr(t, func() error {
		root := newRootCmd(&App{ctx: context.Background()})
		root.SetArgs([]string{"--data-dir", dataDir, "--verbose", "user", "rm", "--username", "alice"})
		root.SilenceUsage = true
		root.SilenceErrors = true
		return root.Execute()
	})
	if err != nil {
		t.Fatalf("user rm: %v\n%s", err, stderr)
	}
	for _, step := range []string{"lock", "backup.remote", "backup.local", "runtime.user.remove", "config.persist", "policy.users", "policy.quota", "verify"} {
		if !strings.Contains(stderr, "progress: "+step+" server=main succeeded in ") {
			t.Fatalf("missing progress for %s:\n%s", step, stderr)
		}
	}
	// The lock, the backup, the change and the verification share one connection,
	// which the command stops when it ends.
	if got := sshtest.Count(t, log, "handshake"); got != 1 {
		t.Fatalf("handshakes: %d, want 1", got)
	}
	if got := sshtest.Count(t, log, "control exit"); got != 1 {
		t.Fatalf("connections stopped: %d, want 1", got)
	}
}

// runJob runs one request through the coordinator, as the machine worker does, and
// waits for it to finish.
func runJob(t *testing.T, ctx context.Context, coordinator *operations.Service, request operations.Request, key string) operations.Job {
	t.Helper()
	plan, err := coordinator.Plan(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	job, err := coordinator.Start(ctx, operations.Start{PlanID: plan.ID, Digest: plan.Digest, Key: key, Confirmed: true})
	if err != nil {
		t.Fatal(err)
	}
	for job.FinishedAt == nil || job.State == "running" {
		select {
		case <-ctx.Done():
			t.Fatal("job did not finish")
		case <-time.After(10 * time.Millisecond):
		}
		if job, err = coordinator.Job(job.ID); err != nil {
			t.Fatal(err)
		}
	}
	return job
}

func TestMachineJobsEachOpenAndStopTheirOwnConnection(t *testing.T) {
	clearTelegramSetupEnv(t)
	log := sshtest.Install(t)
	app := newTestAppWithServer(t, false)
	srv, err := app.store.GetServerByName(app.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"alice", "bob"} {
		user := model.User{ServerID: srv.ID, Username: name, UUID: strings.Repeat(string(rune('1'+i)), 8) + "-1111-1111-1111-111111111111", Email: name + "@global", Enabled: true, QuotaEnabled: true}
		if err := app.store.AddUser(app.ctx, &user); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dir := filepath.Join(app.dataDir, "data")
	coordinator := operations.New(ctx, dir, &deskControl{dataDir: dir, template: app})
	defer coordinator.Close()

	for i, name := range []string{"alice", "bob"} {
		job := runJob(t, ctx, coordinator, operations.Request{Action: "user.rm", Values: map[string]string{"username": name}}, strings.Repeat(string(rune('a'+i)), 32))
		if job.State != "succeeded" {
			t.Fatalf("remove %s: %s %s", name, job.State, job.Code)
		}
		steps := map[string]bool{}
		for _, e := range job.Progress {
			if e.State == progress.Succeeded {
				steps[e.Step] = true
			}
		}
		for _, step := range []string{"lock", "backup.remote", "runtime.user.remove", "config.persist", "verify"} {
			if !steps[step] {
				t.Fatalf("job progress has no finished %s: %+v", step, job.Progress)
			}
		}
		// A long-lived worker must not keep a connection between jobs: each job
		// opens one and stops it when it ends.
		if got := sshtest.Count(t, log, "handshake"); got != i+1 {
			t.Fatalf("handshakes after job %d: %d, want %d", i+1, got, i+1)
		}
		if got := sshtest.Count(t, log, "control exit"); got != i+1 {
			t.Fatalf("connections stopped after job %d: %d, want %d", i+1, got, i+1)
		}
	}
}

func TestMachineWorkerLeavesConnectionsToItsJobs(t *testing.T) {
	for _, tc := range []struct {
		args []string
		own  bool
	}{
		{[]string{"machine", "--stdio"}, false},
		{[]string{"user", "list"}, true},
	} {
		app := &App{ctx: context.Background()}
		root := newRootCmd(app)
		cmd, args, err := root.Find(tc.args)
		if err != nil {
			t.Fatal(err)
		}
		if err := root.PersistentFlags().Set("data-dir", filepath.Join(t.TempDir(), "absent")); err != nil {
			t.Fatal(err)
		}
		cmd.SetContext(context.Background())
		_ = root.PersistentPreRunE(cmd, args)
		shared := ssh.MuxFrom(cmd.Context()) != nil
		app.closeOwnedMux()
		if app.store != nil {
			_ = app.store.Close()
		}
		// The worker lives as long as Desk; a connection it owned would outlive sleep
		// and network changes, so its jobs open their own.
		if shared != tc.own {
			t.Fatalf("%v shares a command-wide connection: %v, want %v", tc.args, shared, tc.own)
		}
	}
}

func TestServerAccessCheckOpensItsOwnConnection(t *testing.T) {
	clearTelegramSetupEnv(t)
	log := sshtest.Install(t)
	app := newTestAppWithServer(t, false)
	srv, err := app.store.GetServerByName(app.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	mux := ssh.NewMux()
	defer mux.Close()
	app.ctx = ssh.WithMux(app.ctx, mux)
	if _, err := app.newRunner("test").Exec(app.ctx, sshFromServer(*srv), "true"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := app.verifySSHAccess(*srv); err != nil {
			t.Fatal(err)
		}
	}
	if got := sshtest.Count(t, log, "handshake"); got != 3 {
		t.Fatalf("handshakes: %d, want one shared and one per access check", got)
	}
	if ssh.MuxFrom(app.ctx) != mux {
		t.Fatal("the access check did not restore the shared connection")
	}
}
