package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/spf13/cobra"

	"xraykeeper/internal/app"
	"xraykeeper/internal/machine"
	"xraykeeper/internal/machine/protocol"
	"xraykeeper/internal/operations"
)

func (a *App) machineCmd() *cobra.Command {
	var stdio bool
	var requestedProtocol int
	cmd := &cobra.Command{Use: "machine", Short: "Serve the local desktop JSON-lines protocol", Args: cobra.NoArgs,
		// The worker serves many jobs for as long as Desk runs: each job opens and closes
		// its own SSH connections (deskControl.BeginJob), so none outlives its job.
		Annotations: map[string]string{"xraykeeper.local-state": "none", sshMuxAnnotation: "per-job", ownErrors: "yes"},
		RunE: func(cmd *cobra.Command, args []string) error {
			if !stdio || requestedProtocol != protocol.Version || a.dryRun {
				return fmt.Errorf("machine requires --stdio --protocol %d and does not support --dry-run", protocol.Version)
			}
			detach, err := a.attachWorker(cmd.Context())
			if err != nil {
				return err
			}
			defer detach()
			backend := app.NewDesktopService(cmd.Context(), a.dataDir)
			control := &deskControl{dataDir: a.dataDir, template: a, interactive: true}
			backend.AttachControl(cmd.Context(), control)
			refreshCtx, stop := context.WithCancel(cmd.Context())
			defer stop()
			go control.watchManagedSubscriptions(refreshCtx)
			defer backend.Close()
			return machine.Serve(cmd.Context(), cmd.InOrStdin(), cmd.OutOrStdout(), backend)
		}}
	cmd.Flags().BoolVar(&stdio, "stdio", false, "Use bounded JSON lines on stdin/stdout")
	cmd.Flags().IntVar(&requestedProtocol, "protocol", 0, "Required machine protocol version")
	return cmd
}

// attachPeriod is how often a worker looks for a workspace that did not exist when it started.
var attachPeriod = time.Second

// attachWorker marks the workspace as open until detach. A worker never creates a workspace, so it
// waits for one that is not there.
func (a *App) attachWorker(ctx context.Context) (detach func(), err error) {
	attach := func() (func(), error) {
		release, err := operations.Attach(a.dataDir)
		if err != nil && !errors.Is(err, operations.ErrBusy) {
			// A file system without locks: an import cannot see this worker, everything else works.
			slog.Warn("the workspace could not be marked as open", "error", err)
			return func() {}, nil
		}
		return release, err
	}
	if _, err := os.Stat(a.dataDir); err == nil {
		return attach()
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(attachPeriod):
			}
			if _, err := os.Stat(a.dataDir); err != nil {
				continue
			}
			if release, err := attach(); err == nil {
				defer release()
				<-ctx.Done()
				return
			}
		}
	}()
	return func() { cancel(); <-done }, nil
}
