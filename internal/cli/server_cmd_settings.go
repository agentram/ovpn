package cli

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"xraykeeper/internal/errtext"
)

func (a *App) newServerSettingsCmd() *cobra.Command {
	return &cobra.Command{Use: "settings <server>", Short: "Show the settings of the next deploy: Telegram bot, security profile, diagnostics, images", Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			srv, err := a.store.GetServerByName(a.ctx, args[0])
			if err != nil {
				return err
			}
			settings, err := a.settingsOf(*srv)
			if err != nil {
				return err
			}
			if !settings.recorded && srv.LastDeployAt != nil {
				values, doubt, err := a.readServerSettings(a.newReader(), *srv)
				if err != nil {
					return err
				}
				if doubt != "" {
					a.warn(srv.Name, "%s", doubt)
				}
				settings.saved = values
				fmt.Fprintf(a.output(), "read from the server; the next deploy or user change saves them in the workspace\n")
			}
			a.printSettings(*srv, settings)
			if len(settings.pending) > 0 {
				fmt.Fprintf(a.output(), "changed after the last deploy: %s; apply with `xraykeeper deploy %s`\n", strings.Join(settings.pending, ", "), srv.Name)
			}
			return nil
		}}
}

func (a *App) newServerSetSettingsCmd() *cobra.Command {
	var fromTerminal bool
	cmd := &cobra.Command{Use: "set-settings <server> [NAME=value | NAME]...", Short: "Save settings of the next deploy: Telegram bot, security profile, diagnostics, images",
		Long: `Save settings of the next deploys of a server. XRAYKEEPER_ at the start of a name can be left out.

  NAME=value   save this value
  NAME         save the value that the variable NAME has in this terminal; use this for secrets
  NAME=        go back to the default value`,
		// Checked before anything is written: a secret in the arguments must not reach the journal.
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) == 0 {
				return errors.New("name the server")
			}
			if len(args) == 1 && !fromTerminal {
				return errors.New("name at least one setting; `xraykeeper server settings <server>` shows them")
			}
			for _, arg := range args[1:] {
				name, value, given := strings.Cut(arg, "=")
				setting, ok := findSetting(name)
				if !ok {
					return fmt.Errorf("unknown setting %q; the names are: %s", name, settingNames())
				}
				if given && value != "" && setting.secret {
					return fmt.Errorf("%s is a secret, and a command line is visible to others: set the variable %s, or %s_FILE with the path of a file, and pass only the name", setting.name, setting.name, setting.name)
				}
			}
			return nil
		},
		RunE: func(_ *cobra.Command, args []string) error {
			srv, err := a.store.GetServerByName(a.ctx, args[0])
			if err != nil {
				return err
			}
			terminal := terminalSettings()
			values := map[string]string{}
			if fromTerminal {
				values = terminal
			}
			var tokens []string
			for _, arg := range args[1:] {
				name, value, given := strings.Cut(arg, "=")
				setting, _ := findSetting(name)
				if !given {
					if value = terminal[setting.name]; value == "" {
						return fmt.Errorf("the variable %s is not set in this terminal", setting.name)
					}
				}
				if given && value == "" && (setting.name == setBotToken || setting.name == setAdminToken) {
					tokens = append(tokens, setting.name)
				}
				values[setting.name] = cleanSetting(setting.name, value)
			}
			for _, name := range sortedKeys(values) {
				if err := checkSettingText(name, values[name]); err != nil {
					return err
				}
			}
			if err := a.keepServerSettings(*srv); err != nil {
				if !fromTerminal || errtext.Code(err) != settingsUnreadable {
					return err
				}
				fmt.Fprintf(a.output(), "warning: the settings of %s could not be read; the variables of this terminal are its settings from now on\n", srv.Name)
			}
			settings, err := a.settingsOf(*srv)
			if err != nil {
				return err
			}
			before := deploySettings{saved: settings.saved}
			after := deploySettings{saved: map[string]string{}}
			for _, s := range deploySettingList {
				after.saved[s.name] = before.saved[s.name]
				if value, ok := values[s.name]; ok {
					after.saved[s.name] = value
				}
			}
			if err := after.check(); err != nil {
				return err
			}
			changed := 0
			for _, s := range deploySettingList {
				if from, to := before.get(s.name), after.get(s.name); from != to {
					changed++
					if s.secret {
						fmt.Fprintf(a.output(), "%s: %s\n", s.name, map[bool]string{true: "saved", false: "removed from the workspace"}[after.saved[s.name] != ""])
					} else {
						fmt.Fprintf(a.output(), "%s: %s -> %s\n", s.name, s.show(from), s.show(to))
					}
				}
			}
			if a.dryRun {
				a.dryRunSummary()
				return nil
			}
			// An adopted server that waits has no deploy in this workspace, but it runs with its settings.
			waits := a.refuseUnacceptedServer(*srv)
			if err := a.saveSettings(*srv, values, srv.LastDeployAt != nil || waits != nil); err != nil {
				return err
			}
			for _, name := range tokens {
				file := map[string]string{setBotToken: "telegram_bot_token", setAdminToken: "telegram_admin_token"}[name]
				fmt.Fprintf(a.output(), "note: the server keeps its token until you delete /opt/xraykeeper/monitoring/secrets/%s there\n", file)
			}
			switch {
			case changed == 0:
				fmt.Fprintln(a.output(), "nothing changed")
			case waits != nil:
				fmt.Fprintf(a.output(), "saved; %v: `xraykeeper server adopt --accept %s`\n", waits, srv.Name)
			case srv.LastDeployAt == nil:
				fmt.Fprintf(a.output(), "saved; `xraykeeper server init %s` uses them\n", srv.Name)
			default:
				fmt.Fprintf(a.output(), "saved; apply with `xraykeeper deploy %s`\n", srv.Name)
			}
			return nil
		}}
	cmd.Flags().BoolVar(&fromTerminal, "from-terminal", false, "Save every setting whose variable is set in this terminal")
	return cmd
}

func settingNames() string {
	names := make([]string, 0, len(deploySettingList))
	for _, s := range deploySettingList {
		names = append(names, strings.TrimPrefix(s.name, settingPrefix))
	}
	slices.Sort(names)
	return strings.Join(names, ", ")
}
