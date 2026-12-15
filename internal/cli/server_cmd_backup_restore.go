package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"ovpn/internal/backup"
	"ovpn/internal/model"
	"ovpn/internal/progress"
	"ovpn/internal/telegrambot"
)

// newServerBackupCmd builds the `server backup` command that snapshots the remote runtime.
func (a *App) newServerBackupCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "backup <server>",
		Short: "Create remote and local backups",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) (err error) {
			srv, err := a.store.GetServerByName(a.ctx, args[0])
			if err != nil {
				return err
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
					Source:   "ovpn-cli",
					Message:  message,
				})
			}()
			runner := a.newRunner("server.backup")
			a.log().Info("creating backup", "server", srv.Name, "host", srv.Host)
			var remotePath string
			err = progress.Step(a.ctx, srv.Name, "backup.remote", func() error {
				var e error
				remotePath, e = backup.RemoteBackup(a.ctx, runner, sshFromServer(*srv), *srv)
				return e
			})
			if err != nil {
				return fmt.Errorf("remote backup for server %s on %s: %w", srv.Name, srv.Host, err)
			}
			fmt.Fprintf(a.output(), "remote backup: %s\n", remotePath)
			if a.dryRun {
				fmt.Fprintln(a.output(), "dry-run: no local backup created or recorded")
				return nil
			}
			var archive, sha string
			err = progress.Step(a.ctx, srv.Name, "backup.local", func() error {
				var e error
				archive, sha, e = backup.LocalBackup(a.dataDir, filepath.Join(a.dataDir, "backups"))
				return e
			})
			if err != nil {
				return fmt.Errorf("local backup for server %s: %w", srv.Name, err)
			}
			rec := &model.BackupRecord{ServerID: srv.ID, Type: "server", Path: archive, SHA256: sha, CreatedBy: os.Getenv("USER"), RemotePath: remotePath}
			if err := a.store.AddBackupRecord(a.ctx, rec); err != nil {
				return err
			}
			fmt.Fprintf(a.output(), "local backup: %s\n", archive)
			return nil
		},
	}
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
					Source:   "ovpn-cli",
					Message:  message,
				})
			}()
			runner := a.newRunner("server.restore")
			a.log().Info("restoring backup", "server", srv.Name, "host", srv.Host, "remote_path", remotePath)
			if err := backup.RemoteRestore(a.ctx, runner, sshFromServer(*srv), *srv, remotePath); err != nil {
				return fmt.Errorf("restore server %s on %s: %w", srv.Name, srv.Host, err)
			}
			if !a.dryRun {
				// The restored runtime can predate the saved settings: report the deploy state
				// as unknown until the next deploy records it again.
				if err := a.store.ClearDeploySettings(a.ctx, srv.ID); err != nil {
					return err
				}
			}
			fmt.Fprintln(a.output(), "restore complete")
			return nil
		},
	}
	cmd.Flags().StringVar(&remotePath, "remote-path", "", "Remote backup archive path")
	return cmd
}
