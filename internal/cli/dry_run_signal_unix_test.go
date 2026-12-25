//go:build unix

package cli

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"xraykeeper/internal/store/local"
)

func TestInterruptedDryRunRemovesItsCopies(t *testing.T) {
	if signal.Ignored(syscall.SIGHUP) {
		t.Skip("SIGHUP is ignored in this process")
	}
	dataDir := seedWorkspace(t)
	scratch := isolateTempDir(t)
	exited := make(chan int, 1)
	exitOnSignal = func(code int) { exited <- code }
	t.Cleanup(func() { exitOnSignal = os.Exit })

	app := &App{ctx: context.Background(), dataDir: dataDir, dryRun: true}
	app.removeOnSignal()
	defer app.stopSignals()
	st, err := local.OpenForDryRun(app.ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := app.tempDir(); err != nil {
		t.Fatal(err)
	}
	if len(mustReadDir(t, scratch)) != 2 {
		t.Fatal("expected a snapshot and a scratch directory")
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-exited:
		if code != 128+int(syscall.SIGHUP) {
			t.Fatalf("exit code %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the signal was not handled")
	}
	assertNoScratch(t, "interrupted dry run", scratch)
	if _, err := app.tempDir(); err == nil {
		t.Fatal("a stopping command created new scratch files")
	}
}
