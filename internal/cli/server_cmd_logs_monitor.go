package cli

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"xraykeeper/internal/deploy"
	"xraykeeper/internal/telegrambot"
)

// newServerLogsCmd builds the `server logs` command that streams remote compose logs.
func (a *App) newServerLogsCmd() *cobra.Command {
	var service string
	var tail int
	var follow bool
	cmd := &cobra.Command{
		Use:   "logs <server>",
		Short: "Show remote docker compose logs",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if tail <= 0 {
				return errors.New("--tail must be > 0")
			}
			serviceArg, err := validateComposeService(service)
			if err != nil {
				return err
			}
			srv, err := a.store.GetServerByName(a.ctx, args[0])
			if err != nil {
				return err
			}
			followArg := ""
			if follow {
				followArg = " --follow"
			}
			remoteCmd := fmt.Sprintf("set -e; cd %s; files='-f docker-compose.yml'; if [ -f docker-compose.monitoring.yml ]; then files='-f docker-compose.yml -f docker-compose.monitoring.yml'; fi; sudo docker compose --env-file .env $files logs --tail %d%s%s", deploy.RemoteDir, tail, followArg, serviceArg)
			runner := a.newRunner("server.logs")
			a.log().Info("fetching remote logs", "server", srv.Name, "host", srv.Host, "service", emptyAsAll(service), "tail", tail, "follow", follow)
			if follow {
				return runner.ExecStream(a.ctx, sshFromServer(*srv), remoteCmd, a.output(), a.output())
			}
			res, err := runner.Exec(a.ctx, sshFromServer(*srv), remoteCmd)
			if err != nil {
				return fmt.Errorf("fetch logs for server %s on %s: %w", srv.Name, srv.Host, err)
			}
			if strings.TrimSpace(res.Stdout) != "" {
				fmt.Fprint(a.output(), res.Stdout)
			}
			if strings.TrimSpace(res.Stderr) != "" {
				fmt.Fprint(os.Stderr, res.Stderr)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&service, "service", "", "Service name: xray|xraykeeper-agent|xraykeeper-certificate|prometheus|alertmanager|grafana|node-exporter|cadvisor|xraykeeper-telegram-bot (default: all)")
	cmd.Flags().IntVar(&tail, "tail", 200, "Number of lines from the end of logs")
	cmd.Flags().BoolVar(&follow, "follow", false, "Follow log output")
	return cmd
}

// newServerMonitorCmd builds the `server monitor` command group for the optional monitoring stack.
func (a *App) newServerMonitorCmd() *cobra.Command {
	monitorCmd := &cobra.Command{
		Use:   "monitor",
		Short: "Manage optional monitoring stack (Prometheus, Alertmanager, Grafana)",
	}
	monitorCmd.AddCommand(
		a.newServerMonitorUpCmd(),
		a.newServerMonitorDownCmd(),
		a.newServerMonitorStatusCmd(),
		a.newServerMonitorTelegramSetupCmd(),
	)
	return monitorCmd
}

// newServerMonitorUpCmd builds the `server monitor up` command that starts the monitoring stack.
func (a *App) newServerMonitorUpCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "up <server>",
		Short: "Start monitoring stack on server",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			srv, err := a.store.GetServerByName(a.ctx, args[0])
			if err != nil {
				return err
			}
			runner := a.newRunner("server.monitor.up")
			if err := deploy.MonitoringUpRemote(a.ctx, runner, sshFromServer(*srv)); err != nil {
				return err
			}
			fmt.Fprintln(a.output(), "monitoring stack started")
			return nil
		},
	}
}

// newServerMonitorDownCmd builds the `server monitor down` command that stops the monitoring stack.
func (a *App) newServerMonitorDownCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "down <server>",
		Short: "Stop monitoring stack on server",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			srv, err := a.store.GetServerByName(a.ctx, args[0])
			if err != nil {
				return err
			}
			runner := a.newRunner("server.monitor.down")
			if err := deploy.MonitoringDownRemote(a.ctx, runner, sshFromServer(*srv)); err != nil {
				return err
			}
			fmt.Fprintln(a.output(), "monitoring stack stopped")
			return nil
		},
	}
}

// newServerMonitorStatusCmd builds the `server monitor status` command.
func (a *App) newServerMonitorStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status <server>",
		Short: "Show monitoring stack status on server",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			srv, err := a.store.GetServerByName(a.ctx, args[0])
			if err != nil {
				return err
			}
			runner := a.newRunner("server.monitor.status")
			out, err := deploy.MonitoringStatusRemote(a.ctx, runner, sshFromServer(*srv))
			if err != nil {
				return err
			}
			fmt.Fprintln(a.output(), out)
			return nil
		},
	}
}

// newServerMonitorTelegramSetupCmd builds the command that installs the Telegram bot token on the host.
func (a *App) newServerMonitorTelegramSetupCmd() *cobra.Command {
	var setup struct {
		token         string
		notifyChatIDs string
		ownerUserID   string
		monitorUp     bool
		testNotify    bool
	}
	cmd := &cobra.Command{
		Use:   "telegram-setup <server>",
		Short: "Automate Telegram monitoring setup (token, deploy, monitor up, test notify)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			token := strings.TrimSpace(setup.token)
			if token == "" {
				token = envOr("XRAYKEEPER_TELEGRAM_BOT_TOKEN", "")
			}
			if strings.TrimSpace(token) == "" {
				return errors.New("telegram token is required; pass --token or set XRAYKEEPER_TELEGRAM_BOT_TOKEN / XRAYKEEPER_TELEGRAM_BOT_TOKEN_FILE")
			}

			notifyChatIDs, ownerUserID := strings.TrimSpace(setup.notifyChatIDs), strings.TrimSpace(setup.ownerUserID)
			if notifyChatIDs == "" {
				notifyChatIDs = envOr(setNotifyChatIDs, "")
			}
			if ownerUserID == "" {
				ownerUserID = envOr(setOwnerUserID, "")
			}
			if _, err := telegrambot.ParseIDSetCSV(notifyChatIDs); notifyChatIDs != "" && err != nil {
				return fmt.Errorf("invalid notify chat ids: %w", err)
			}
			if ownerUserID != "" {
				ids, err := telegrambot.ParseIDSliceCSV(ownerUserID)
				if err != nil {
					return fmt.Errorf("invalid owner user id: %w", err)
				}
				if len(ids) != 1 {
					return errors.New("provide exactly one numeric telegram user id as the owner")
				}
			}
			srv, err := a.store.GetServerByName(a.ctx, args[0])
			if err != nil {
				return err
			}
			// The server can have IDs that this workspace did not save yet. In a preview the deploy
			// below says why they cannot be read.
			if err := a.keepServerSettings(*srv); err != nil && !a.dryRun {
				return err
			}
			settings, err := a.settingsOf(*srv)
			if err != nil {
				return err
			}
			// A new token does not need the IDs of an earlier setup again.
			notifyChatIDs = firstNonEmpty(notifyChatIDs, settings.get(setNotifyChatIDs))
			if notifyChatIDs != "" {
				if _, err := telegrambot.ParseIDSetCSV(notifyChatIDs); err != nil {
					return fmt.Errorf("invalid notify chat ids: %w", err)
				}
			}
			ownerUserID = firstNonEmpty(ownerUserID, settings.get(setOwnerUserID))
			ownerUserID = inferTelegramOwnerUserID(ownerUserID, notifyChatIDs)
			ownerIDs, err := telegrambot.ParseIDSliceCSV(ownerUserID)
			if err != nil {
				return fmt.Errorf("invalid owner user id: %w", err)
			}
			if len(ownerIDs) != 1 {
				return errors.New("owner user id is required when notify chat ids are empty; provide exactly one numeric telegram user id")
			}
			ownerUserID, notifyChatIDs = fmt.Sprintf("%d", ownerIDs[0]), cleanSetting(setNotifyChatIDs, notifyChatIDs)
			if notifyChatIDs == "" {
				notifyChatIDs = ownerUserID
			}

			fmt.Fprintf(a.output(), "telegram setup plan for %s (%s)\n", srv.Name, srv.Host)
			fmt.Fprintf(a.output(), "- upload token file: %s\n", deploy.RemoteDir+"/monitoring/secrets/telegram_bot_token")
			fmt.Fprintf(a.output(), "- notify chat ids: %s\n", emptyAsAll(notifyChatIDs))
			fmt.Fprintf(a.output(), "- owner user id: %s\n", emptyAsAll(ownerUserID))
			fmt.Fprintf(a.output(), "- deploy runtime bundle: %v\n", true)
			fmt.Fprintf(a.output(), "- start monitoring stack: %v\n", setup.monitorUp)
			fmt.Fprintf(a.output(), "- send test telegram notify: %v\n", setup.testNotify)
			fmt.Fprintf(a.output(), "- dry-run mode: %v\n", a.dryRun)

			// A setting that a deploy refuses must stop the setup before anything is saved.
			settings.terminal[setNotifyChatIDs], settings.terminal[setOwnerUserID] = notifyChatIDs, ownerUserID
			if err := settings.checkEnv(srv.Name); err != nil {
				return err
			}
			restoreEnv := setEnvOverrides(map[string]string{
				"XRAYKEEPER_TELEGRAM_NOTIFY_CHAT_IDS": notifyChatIDs,
				"XRAYKEEPER_TELEGRAM_OWNER_USER_ID":   ownerUserID,
			})
			defer restoreEnv()

			if !a.dryRun {
				// The setup is what the operator wants from now on, so later deploys keep it.
				if err := a.saveSettings(*srv, map[string]string{setNotifyChatIDs: notifyChatIDs, setOwnerUserID: ownerUserID, setBotToken: token}, true); err != nil {
					return err
				}
			}
			if err := a.initOrDeployServer(*srv, false); err != nil {
				return err
			}
			if err := a.uploadTelegramBotToken(*srv, token); err != nil {
				return err
			}
			// Force-recreate the bot container so the newly written token file is picked up.
			// The deploy above may have started the bot with the old on-disk token before
			// uploadTelegramBotToken replaced the file.
			restartRunner := a.newRunner("server.monitor.telegram_setup.restart")
			if err := deploy.RestartTelegramBotRemote(a.ctx, restartRunner, sshFromServer(*srv)); err != nil {
				return err
			}
			if setup.monitorUp {
				runner := a.newRunner("server.monitor.telegram_setup.up")
				if err := deploy.MonitoringUpRemote(a.ctx, runner, sshFromServer(*srv)); err != nil {
					return err
				}
			}
			if err := a.waitForRemoteHTTPReady(*srv, a.telegramBotURL(*srv, "/health"), 45*time.Second); err != nil {
				return fmt.Errorf("telegram bot did not become ready on %s: %w; check `xraykeeper server logs %s --service xraykeeper-telegram-bot --tail 200`", srv.Host, err, srv.Name)
			}
			if setup.testNotify {
				_, err := a.fetchRemoteHTTP(*srv, "POST", a.telegramNotifyURL(*srv), telegrambot.NotifyEvent{
					Event:    "telegram_setup",
					Status:   "success",
					Severity: "info",
					Source:   "xraykeeper-cli",
					Message:  fmt.Sprintf("telegram setup completed for server %s", srv.Name),
				})
				if err != nil {
					return fmt.Errorf("send test telegram notification: %w", err)
				}
			}
			fmt.Fprintln(a.output(), "telegram setup complete")
			return nil
		},
	}
	cmd.Flags().StringVar(&setup.token, "token", "", "Telegram bot token (or set XRAYKEEPER_TELEGRAM_BOT_TOKEN / XRAYKEEPER_TELEGRAM_BOT_TOKEN_FILE)")
	cmd.Flags().StringVar(&setup.notifyChatIDs, "notify-chat-ids", "", "Comma-separated Telegram chat IDs for alerts/events")
	cmd.Flags().StringVar(&setup.ownerUserID, "owner-user-id", "", "Telegram owner user ID")
	cmd.Flags().BoolVar(&setup.monitorUp, "monitor-up", true, "Bring monitoring stack up after deploy")
	cmd.Flags().BoolVar(&setup.testNotify, "test-notify", true, "Send a test Telegram notification after setup")
	return cmd
}
