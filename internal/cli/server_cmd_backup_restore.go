package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/spf13/cobra"

	"xraykeeper/internal/backup"
	"xraykeeper/internal/model"
	"xraykeeper/internal/progress"
	"xraykeeper/internal/telegrambot"
	"xraykeeper/internal/util"
)

// newServerBackupCmd builds the `server backup` command that snapshots the remote runtime.
func (a *App) newServerBackupCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "backup <server>",
		Short: "Create remote and local backups",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, err := a.backupServer(args[0], backup.ReasonManual)
			return err
		},
	}
	cmd.AddCommand(a.newServerBackupListCmd())
	return cmd
}

// newServerBackupListCmd builds the `server backup list` command.
func (a *App) newServerBackupListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list <server>",
		Short: "List the backups of a server and why each was made",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			srv, err := a.store.GetServerByName(a.ctx, args[0])
			if err != nil {
				return err
			}
			dir := filepath.Join(a.dataDir, "backups")
			workspace, err := backup.ListLocal(dir)
			if err != nil {
				return err
			}
			fmt.Fprintf(a.output(), "Workspace backups in %s, with all servers and users:\n%s\n", dir, renderBackupTable(workspace))
			// The server comes last: when it is gone, the workspace backups are still listed.
			remote, err := backup.ListRemote(a.ctx, a.newRunner("server.backup.list"), sshFromServer(*srv), *srv)
			if err != nil {
				return err
			}
			if a.dryRun {
				fmt.Fprintf(a.output(), "dry-run: backups on %s were not read\n", srv.Name)
				return nil
			}
			fmt.Fprintf(a.output(), "Backups on %s:\n%s\n", srv.Name, renderBackupTable(remote))
			if len(remote) > 0 {
				fmt.Fprintf(a.output(), "restore one with `xraykeeper server restore %s --remote-path <archive>`\n", srv.Name)
			}
			return nil
		},
	}
}

func renderBackupTable(archives []backup.Archive) string {
	if len(archives) == 0 {
		return "no backups"
	}
	tw := table.NewWriter()
	tw.SetStyle(table.StyleRounded)
	tw.AppendHeader(table.Row{"Created (UTC)", "Reason", "Size", "Archive"})
	for _, archive := range archives {
		tw.AppendRow(table.Row{archive.Created.UTC().Format("2006-01-02 15:04:05"), archive.Reason.Label(), formatTrafficBytes(archive.Size), archive.Path})
	}
	return tw.Render()
}

// backupReason names the change that an operation makes a backup for.
func backupReason(action string) backup.Reason {
	if userGlobalMutation(subscriptionUserAction(action)) || action == "user.reconcile" {
		return backup.ReasonUser
	}
	switch action {
	case "update.apply":
		return backup.ReasonUpdate
	case "deploy", "server.init", "server.ha-apply":
		return backup.ReasonDeploy
	case "server.restore":
		return backup.ReasonRestore
	case "server.backup":
		return backup.ReasonManual
	case "restart", "server.monitor.up", "server.monitor.down", "server.monitor.telegram-setup", "user.debug.start", "user.debug.stop":
		return backup.ReasonService
	}
	return backup.ReasonServer
}

// workspaceArchive is a finished archive of the workspace.
type workspaceArchive struct{ path, sha string }

// backupServer makes a backup of the remote runtime and of the workspace and returns its record. A
// dry run records nothing.
func (a *App) backupServer(name string, reason backup.Reason) (rec model.BackupRecord, err error) {
	srv, err := a.store.GetServerByName(a.ctx, name)
	if err != nil {
		return rec, err
	}
	defer func() {
		status := "success"
		severity := "info"
		message := fmt.Sprintf("server=%s host=%s", srv.Name, srv.Host)
		if err != nil {
			status = "failure"
			severity = "error"
			message = err.Error()
		}
		a.sendTelegramNotifyEvent(*srv, telegrambot.NotifyEvent{
			Event:    "backup",
			Status:   status,
			Severity: severity,
			Source:   "xraykeeper-cli",
			Message:  message,
		})
	}()
	runner := a.newRunner("server.backup")
	a.log().Info("creating backup", "server", srv.Name, "host", srv.Host)
	var remotePath string
	err = progress.Step(a.ctx, srv.Name, "backup.remote", func() error {
		var e error
		remotePath, e = backup.RemoteBackup(a.ctx, runner, sshFromServer(*srv), *srv, reason)
		return e
	})
	if err != nil {
		return rec, fmt.Errorf("remote backup for server %s on %s: %w", srv.Name, srv.Host, err)
	}
	fmt.Fprintf(a.output(), "remote backup: %s\n", remotePath)
	if a.dryRun {
		fmt.Fprintln(a.output(), "dry-run: no local backup created or recorded")
		return rec, nil
	}
	var archive, sha string
	err = progress.Step(a.ctx, srv.Name, "backup.local", func() error {
		if a.workspaceArchive != nil {
			archive, sha = a.workspaceArchive.path, a.workspaceArchive.sha
			return nil
		}
		var e error
		archive, sha, e = backup.LocalBackup(a.dataDir, filepath.Join(a.dataDir, "backups"), reason)
		return e
	})
	if err != nil {
		return rec, fmt.Errorf("local backup for server %s: %w", srv.Name, err)
	}
	rec = model.BackupRecord{ServerID: srv.ID, Type: "server", Path: archive, SHA256: sha, CreatedBy: os.Getenv("USER"), RemotePath: remotePath}
	if err := a.store.AddBackupRecord(a.ctx, &rec); err != nil {
		return rec, err
	}
	fmt.Fprintf(a.output(), "local backup: %s\n", archive)
	return rec, nil
}

// newServerRestoreCmd builds the `server restore` command that restores a remote backup archive.
func (a *App) newServerRestoreCmd() *cobra.Command {
	var remotePath string
	cmd := &cobra.Command{
		Use:   "restore <server>",
		Short: "Restore remote stack from a remote backup archive",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) (err error) {
			if remotePath == "" {
				return errors.New("--remote-path is required")
			}
			srv, err := a.store.GetServerByName(a.ctx, args[0])
			if err != nil {
				return err
			}
			if err := a.refuseOtherInstall(*srv); err != nil {
				return err
			}
			defer func() {
				status := "success"
				severity := "info"
				message := fmt.Sprintf("server=%s host=%s remote_path=%s", srv.Name, srv.Host, remotePath)
				if err != nil {
					status = "failure"
					severity = "error"
					message = err.Error()
				}
				a.sendTelegramNotifyEvent(*srv, telegrambot.NotifyEvent{
					Event:    "restore",
					Status:   status,
					Severity: severity,
					Source:   "xraykeeper-cli",
					Message:  message,
				})
			}()
			runner := a.newRunner("server.restore")
			a.log().Info("restoring backup", "server", srv.Name, "host", srv.Host, "remote_path", remotePath)
			if !a.dryRun {
				// The restored runtime can predate the saved settings, so the deploy state is unknown until
				// the next deploy. A connection that is lost in the middle must not leave the old record.
				if err := a.recordRestore(*srv); err != nil {
					return err
				}
			}
			notes, err := backup.RemoteRestoreNotes(a.ctx, runner, sshFromServer(*srv), *srv, remotePath)
			if err != nil {
				return fmt.Errorf("restore server %s on %s: %w", srv.Name, srv.Host, err)
			}
			if !a.dryRun {
				// The archive has the record of an older change, maybe of another computer.
				if err := a.markChange(*srv); err != nil {
					return err
				}
			}
			fmt.Fprintln(a.output(), "restore complete")
			for _, note := range notes {
				fmt.Fprintf(a.output(), "note: %s\n", note)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&remotePath, "remote-path", "", "Remote backup archive path")
	return cmd
}

// recordRestore notes that the version and the settings that the server runs are not known. The archive
// has the subscriptions of its time too, so the present ones wait to be sent again.
func (a *App) recordRestore(srv model.Server) error {
	if err := a.store.ClearDeploySettings(a.ctx, srv.ID); err != nil {
		return err
	}
	now := util.NowUTC()
	if err := a.store.AddDeployRevision(a.ctx, &model.DeployRevision{ServerID: srv.ID, Revision: now.Format("20060102T150405"),
		AppliedBy: os.Getenv("USER"), AppliedAt: now, Status: "restored", Description: "restored from a backup"}); err != nil {
		return err
	}
	if on, err := a.store.SubscriptionDelivery(a.ctx, srv.ID); err != nil || !on {
		return err
	}
	return markDeliveryPending(a.deliveryPendingPath())
}
