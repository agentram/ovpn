package cli

import (
	"sort"
	"strings"

	"xraykeeper/internal/model"
	"xraykeeper/internal/operations"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

var deskAreas = map[string]string{"user": "users", "subscription": "users", "server": "servers", "deploy": "servers", "restart": "servers", "update": "servers", "config": "servers", "stats": "overview", "doctor": "servers", "observe": "activity", "version": "settings"}
var deskRead = map[string]bool{
	"subscription.list": true, "subscription.info": true,
	"server.inspect": true, "server.settings": true, "server.test": true, "server.backup.list": true, "server.list": true, "server.status": true, "server.profile.list": true, "server.backend.list": true, "server.reality.check": true, "server.reality.suggest": true, "server.logs": true, "server.monitor.status": true,
	"user.list": true, "user.show": true, "user.top": true, "user.link": true, "user.diagnose": true, "user.debug.list": true, "user.debug.show": true, "user.plan": true, "user.probe": true,
	"stats": true, "stats.user": true, "config.render": true, "config.validate": true, "doctor": true, "update": true, "observe.status": true, "version": true, "subscription.serve": true, "observe.run": true,
}
var deskTitles = map[string]string{
	"server.subscription": "Publish server in subscriptions", "server.delivery": "Serve subscriptions from server", "subscription.sync": "Refresh subscriptions",
	"user.subscription.create": "Create subscription", "user.subscription.disable": "Disable VPN and subscription",
	"user.subscription.issue": "Issue subscription access", "subscription.list": "Subscription status",
	"subscription.info": "Support contact and announcement", "subscription.set-info": "Change support contact and announcement",

	"user.invite": "Create setup code", "user.add": "Add user", "user.rm": "Delete user", "user.enable": "Enable access", "user.disable": "Disable access", "user.quota-set": "Change traffic limit", "user.quota-reset": "Remove traffic block", "user.expiry-set": "Set access end date", "user.expiry-clear": "Remove access end date",
	"user.link": "Show connection link", "user.qr": "Save QR image", "user.export": "Export access", "user.reconcile": "Repair user records", "user.plan": "Review access change", "user.show": "User details", "user.list": "Users", "user.top": "Traffic leaders", "user.probe": "Check connection", "user.diagnose": "Explain connection problem",
	"user.debug.start": "Start detailed recording", "user.debug.stop": "Stop detailed recording", "user.debug.list": "Active recordings", "user.debug.show": "Connection recording",
	"user.subscription.export": "Export profile list", "user.subscription.publish": "Publish profile list", "subscription.invite": "Create setup code", "subscription.revoke": "Revoke profile updates", "subscription.serve": "Start profile delivery",
	"server.ha-apply": "Apply HA configuration", "server.inspect": "Check server address", "server.test": "Check SSH access", "server.add": "Add server", "server.init": "Install XrayKeeper", "server.list": "Servers", "server.status": "Check services", "server.backup": "Create backup", "server.backup.list": "Backups", "server.restore": "Restore backup", "server.cleanup": "Remove XrayKeeper from server", "server.logs": "View logs",
	"server.set-ssh": "Update SSH access", "server.set-host": "Change server address", "server.remove": "Remove server from XrayKeeper", "server.disable": "Take server out of use", "server.enable": "Take server into use", "server.set-xray-version": "Change Xray version", "server.settings": "Deploy settings", "server.set-settings": "Change deploy settings", "server.take-over": "Go on from this computer", "server.set-reality-target": "Change connection destination", "server.set-reality-min-client-version": "Set client compatibility", "server.reality.check": "Check connection destination", "server.reality.suggest": "Suggest connection destination", "server.set-country": "Set server country", "server.set-domain": "Set server domain", "server.certificate": "Get TLS certificate",
	"server.profile.list": "Connection methods", "server.profile.enable": "Enable connection method", "server.profile.disable": "Disable connection method", "server.profile.switch": "Choose default connection method",
	"server.backend.attach": "Add backend", "server.backend.detach": "Remove backend", "server.backend.list": "Backend pool",
	"server.monitor.up": "Enable server monitoring", "server.monitor.down": "Stop server monitoring", "server.monitor.status": "Monitoring status", "server.monitor.telegram-setup": "Set up Telegram alerts",
	"deploy": "Apply server configuration", "restart": "Restart services", "update": "Check for updates", "update.apply": "Update servers", "doctor": "Find connection problems", "config.render": "Preview server configuration", "config.validate": "Validate configuration", "stats": "Traffic totals", "stats.user": "Daily traffic", "stats.sync": "Refresh traffic",
	"observe.status": "Check history", "observe.run": "Start continuous checks", "observe.install": "Install diagnostic tool", "observe.tool-set": "Choose diagnostic tool", "observe.policy.add": "Add custom checks", "observe.policy.pause": "Pause custom checks", "observe.policy.rm": "Remove custom checks", "observe.once": "Run custom checks", "observe.diagnose": "Run advanced diagnostics", "version": "Application version",
}

func actionID(command *cobra.Command) string {
	return strings.ReplaceAll(strings.TrimPrefix(command.CommandPath(), "xraykeeper "), " ", ".")
}
func secretField(name string) bool {
	for _, word := range []string{"password", "token", "private-key", "encryption", "uuid", "email"} {
		if strings.Contains(name, word) {
			return true
		}
	}
	return false
}

// terminalOnly reports commands that are not operations of the Desk. A copy of the workspace needs a
// password, which must not get into a plan, and an import replaces the workspace under the worker. An
// adopted server is reviewed before it is saved, and a plan has no place for what the server answered.
func terminalOnly(cmd *cobra.Command) bool {
	return cmd.Name() == "machine" || cmd.Name() == "adopt" || cmd.Name() == "setup" || cmd.HasParent() && cmd.Parent().Name() == "workspace"
}

// commandCatalog is also checked against the complete Cobra command tree.
func commandCatalog(root *cobra.Command) []operations.Action {
	result := []operations.Action{}
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		if cmd.RunE != nil && !terminalOnly(cmd) {
			id := actionID(cmd)
			title := deskTitles[id]
			if title == "" {
				title = cmd.Short
			}
			a := operations.Action{ID: id, Title: title, Area: deskAreas[strings.Split(id, ".")[0]], Description: cmd.Short, Mutation: !deskRead[id], Destructive: id == "server.backend.detach" || id == "user.reconcile" || id == "user.rm" || id == "server.cleanup" || id == "server.remove" || id == "server.restore" || id == "subscription.revoke" || id == disableSubscription || id == "server.delivery", Fields: []operations.Field{}, Arguments: []operations.Field{}}
			cmd.Flags().VisitAll(func(flag *pflag.Flag) {
				if flag.Name == "help" || flag.Hidden {
					return
				}
				// Desk shows its own QR code for issued subscription access.
				if (flag.Name == "qr" || flag.Name == "qr-file") && (id == createSubscription || id == "user.subscription.issue") {
					return
				}
				required := len(flag.Annotations[cobra.BashCompOneRequiredFlag]) > 0
				secret := secretField(flag.Name)
				value := flag.DefValue
				if secret || flag.Name == "ssh-identity" || flag.Name == "ssh-known-hosts" {
					value = ""
				}
				a.Fields = append(a.Fields, operations.Field{Name: flag.Name, Label: flag.Usage, Type: flag.Value.Type(), Options: fieldOptions(flag.Name), Default: value, Required: required, Secret: secret, Advanced: !required && flag.Name != "ssh-user" && flag.Name != "ssh-identity" && flag.Name != "ssh-port" && flag.Name != "expiry" && flag.Name != "quota-bytes" && flag.Name != "monthly-gb" && flag.Name != "date" && flag.Name != "confirm-traffic" && flag.Name != "engine" && flag.Name != "profile"})
				if flag.Name == "format" && (id == createSubscription || id == "user.subscription.issue") {
					field := &a.Fields[len(a.Fields)-1]
					field.Options = []string{"code", "link"}
					field.Advanced = false
				}
				if id == "server.subscription" && flag.Name == "publish" {
					a.Fields[len(a.Fields)-1].Advanced = false
				}
			})
			for _, arg := range strings.Fields(cmd.Use)[1:] {
				if strings.HasPrefix(arg, "<") {
					name := strings.Trim(arg, "<>")
					a.Arguments = append(a.Arguments, operations.Field{Name: name, Label: name, Type: "string", Options: fieldOptions(name), Required: true})
				}
			}
			result = append(result, a)
		}
		for _, child := range cmd.Commands() {
			walk(child)
		}
	}
	walk(root)
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}

func fieldOptions(name string) []string {
	if name != "profile" {
		return nil
	}
	var out []string
	for _, profile := range model.SupportedTransportProfiles() {
		out = append(out, profile.Name)
	}
	return out
}
