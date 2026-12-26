//go:build unix

package cli

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"
)

// TestInterruptedCheckOfACopyCleansUp checks that an interrupt ends a dry run of the import through
// its own cleanup, and not in the middle of it.
func TestInterruptedCheckOfACopyCleansUp(t *testing.T) {
	if signal.Ignored(syscall.SIGHUP) {
		t.Skip("SIGHUP is ignored in this process")
	}
	exited := make(chan int, 1)
	exitOnSignal = func(code int) { exited <- code }
	t.Cleanup(func() { exitOnSignal = os.Exit })
	c := &workspaceCopy{App: &App{ctx: context.Background(), dryRun: true}}
	c.removeOnSignal()
	ctx, stop := c.interruptible()
	defer stop()
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the signal was not handled")
	}
	select {
	case <-exited:
		t.Error("the process ended before the cleanup")
	case <-time.After(100 * time.Millisecond):
	}
}
