// Package errtext says in plain words what an error code means and what to do next. The codes stay
// the same for scripts and other clients; only the command line prints these texts.
package errtext

import (
	"errors"
	"strings"
)

// Text is one sentence with the cause and one with the next step.
type Text struct{ Cause, Next string }

var texts = map[string]Text{
	"SSH_HOST_UNREACHABLE":         {"the server did not answer over SSH", "Check the address and the SSH port, and that the server is running: `xraykeeper server list`."},
	"SSH_HOST_KEY_CHANGED":         {"the SSH host key of the server is not the saved one", "Do not continue before you know why. After a reinstallation compare the fingerprint in the console of your provider, then run `xraykeeper server set-ssh <server> --trust-fingerprint SHA256:...`."},
	"SSH_HOST_KEY_UNKNOWN":         {"the SSH host key of the server is not trusted yet", "Run `xraykeeper server inspect --host <address>`, compare the fingerprint in the console of your provider, then run `xraykeeper server set-ssh <server> --trust-fingerprint SHA256:...`."},
	"SSH_ACCESS_FAILED":            {"the server refused the SSH login", "Check the SSH user and the key: `xraykeeper server set-ssh <server> --ssh-user <user> --ssh-identity <private key>`."},
	"SSH_PASSWORD_REFUSED":         {"the server refused the password", "Check the password and that the provider allows a login with it. A server that takes only keys needs yours: add it in the panel of the provider."},
	"SSH_PASSWORD_CHANGE_REQUIRED": {"the server wants a new password before anything else", "Log in once with `ssh` or in the console of your provider, set a new password, then try again with it."},
	"SSH_KEY_INSTALL_FAILED":       {"the SSH key could not be installed", "Add the key in the panel of your provider, or try again."},
	"SSH_SUDO_REQUIRED":            {"the SSH user cannot run sudo without a password", "Log in as root, or give this user passwordless sudo on the server."},

	"SERVER_NOT_READY":               {"the server is not ready for an installation, and nothing was changed on it", "Run `xraykeeper server test <server>` and fix what it reports."},
	"SERVER_IN_USE":                  {"another workspace installed XrayKeeper on this server", "Manage it from the computer that installed it, or, if this computer has no servers of its own, run `xraykeeper workspace export` there and `xraykeeper workspace import` here. If that computer is lost, run `xraykeeper server adopt`. To give up its users and links instead, run `xraykeeper server cleanup <server> --confirm CLEANUP` and install again."},
	"SERVER_NOT_ACCEPTED":            {"this server was adopted with differences that nobody accepted yet, so nothing was changed on it", "Read them and decide: `xraykeeper server adopt --accept <server>`."},
	"SERVER_ADOPT_CONFLICT":          {"the server does not fit the other servers of this workspace, so nothing was saved", "Make both sides equal and run the command again, or adopt the server into a workspace of its own with `--data-dir <folder>`."},
	"SERVER_TOO_OLD":                 {"the server has a version before 2.0, which this version cannot read", "Update it from the computer that manages it, with the guide for the move from version 1. If that computer is lost, restore a copy of its workspace. Do not install over it: people would lose their access."},
	"STATE_OUTDATED":                 {"the server was changed from another computer", "Make the change on that computer, or run `xraykeeper workspace export` there and `xraykeeper workspace import --replace` here. To go on from this computer on purpose, run `xraykeeper server take-over <server>`: it shows what would be lost. A server that still waits after `xraykeeper server adopt`: run `xraykeeper server remove <server> --confirm <server>` and adopt it again."},
	"CHANGE_UNREADABLE":              {"the last change of the server could not be read, so nothing was changed", "Run `xraykeeper doctor <server>`: sudo without a password must work there. Then run the command again."},
	"SETTINGS_UNREADABLE":            {"the settings of the server could not be read", "Check the server with `xraykeeper doctor <server>` and run the command again. If its Xray configuration is damaged, set the variables that you used for it in this terminal and run `xraykeeper server set-settings <server> --from-terminal`."},
	"SERVER_BUSY":                    {"another command works on this server", "Wait until it ends and run the command again."},
	"APPLY_UNVERIFIED":               {"the server did not confirm the change", "Run `xraykeeper doctor <server>`, then run the command again."},
	"BACKUP_FAILED":                  {"the backup before the change failed, so nothing was changed", "Check the free disk space on the server and on this computer, then run the command again."},
	"DEPENDENCY_FAILED":              {"an earlier step failed, so this one did not start", "Fix the earlier step and run the command again."},
	"INTERRUPTED":                    {"the command was interrupted", "Run it again."},
	"NO_ENABLED_SERVERS":             {"no server is in use", "Add one with `xraykeeper server add` and `xraykeeper server init <server>`, or run `xraykeeper server enable <server>`."},
	"IDENTITY_CONFLICT":              {"the servers have different records of this user", "Run `xraykeeper user reconcile`."},
	"USER_ASSIGNMENT_CONFLICT":       {"the change does not fit the servers where this user exists", "See who has access where: `xraykeeper user list --server <server>`."},
	"HA_BACKENDS_REQUIRED":           {"the entry server has no backend", "Attach one: `xraykeeper server backend attach --proxy <entry> --backend <server>`."},
	"HA_BACKENDS_INCOMPATIBLE":       {"the backends have different connection settings", "Give all of them the same profiles and REALITY settings, then deploy them."},
	"DELIVERY_UNAVAILABLE":           {"no server delivers subscriptions", "Turn it on: `xraykeeper server delivery <server> --enable`."},
	"DELIVERY_HELD":                  {"the workspace came from a copy, so its subscriptions are not sent to the server until you confirm it", "Check that the copy has everybody: `xraykeeper user list`. Then run `xraykeeper subscription sync`."},
	"DELIVERY_HOST_ACTIVE":           {"this server delivers subscriptions", "Turn that off first: `xraykeeper server delivery <server> --disable`."},
	"SUBSCRIPTION_NO_READY_PROFILES": {"no server can give this user a profile", "Check that the user is enabled, not expired and within the traffic limit, and that a server is deployed and answers: `xraykeeper user show --username <user>`."},
	"SUBSCRIPTION_NODE_UNAVAILABLE":  {"some servers did not answer; their last published profiles were kept", "Run `xraykeeper subscription sync` when they answer."},
	"SUBSCRIPTION_USER_NOT_FOUND":    {"no server has this user", "Check the name: `xraykeeper user list`."},
	"SUBSCRIPTION_LABELS_INVALID":    {"two profiles of the subscription have the same name", "Give the servers different names or countries."},
	"SUBSCRIPTION_INFO_INVALID":      {"the saved support contact or announcement is damaged", "Save them again: `xraykeeper subscription set-info --help`."},
	"TRAFFIC_CONFIRMATION_REQUIRED":  {"this check sends traffic through the server", "Add `--confirm-traffic` to agree."},

	"CERTIFICATE_TERMS_REQUIRED":        {"the terms of the certificate authority are not accepted", "Read them, then run the command again with `--accept-terms`."},
	"CERTIFICATE_TERMS_CHANGED":         {"the certificate authority wants you to do something on its own page", "Open the link in the message and follow it, then run the command again. Another authority can be named with `--directory`."},
	"CERTIFICATE_DOMAIN_ELSEWHERE":      {"the domain does not lead to this server", "Create or correct the DNS record of the domain (type A with the IPv4 address of the server; remove an AAAA record that is not this server), wait a few minutes and run the command again. A VPN on this computer can show wrong addresses: turn it off, or add `--ignore-dns`."},
	"CERTIFICATE_PORT_BUSY":             {"another program uses port 80 of the server", "See which one with `sudo ss -ltnp 'sport = :80'` on the server and stop it. The port must be free at each renewal. If the program is `xraykeeper-agent`, another attempt to get the certificate is running: wait three minutes."},
	"CERTIFICATE_PORT_CLOSED":           {"the authority could not connect to port 80 of the server", "Allow incoming TCP 80 in the panel of your provider and in the firewall of the server (`sudo ufw allow 80/tcp`), and keep it open for renewals. Then run the command again."},
	"CERTIFICATE_WRONG_ANSWER":          {"something else answered for the domain", "Check that every address of the domain, also an IPv6 one, is this server and that no proxy or CDN stands before it. Then run the command again."},
	"CERTIFICATE_RATE_LIMITED":          {"the authority does not take more attempts for now", "Wait until the time in the message, or an hour if there is none. Fix the cause of earlier failures first: they count too."},
	"CERTIFICATE_CAA":                   {"a CAA record of the domain forbids this authority", "Allow `letsencrypt.org` in the CAA records of the domain, or remove them."},
	"CERTIFICATE_AUTHORITY_UNREACHABLE": {"the certificate authority did not answer the server", "Check that the server can open outgoing HTTPS connections, and run the command again later."},
	"CERTIFICATE_REFUSED":               {"the authority refused the certificate", "Read its answer above. Another authority can be named with `--directory`."},
	"CERTIFICATE_FAILED":                {"the certificate could not be saved on the server", "Check the free disk space on the server, then run the command again."},
	"CERTIFICATE_NOT_MANAGED":           {"XrayKeeper did not get the certificate of this server", "Renew it where it comes from, for example with the Ansible security playbook. To let XrayKeeper take over, stop the old renewal (`sudo certbot delete` on the server) and add `--replace`."},

	"SERVER_NOT_FOUND":          {"this workspace has no such server", "See the names: `xraykeeper server list`."},
	"USER_NOT_FOUND":            {"this server has no such user", "See the names: `xraykeeper user list --server <server>`."},
	"INVALID_PARAMS":            {"a value is missing or not allowed", "Run the command with `--help` to see its values."},
	"STALE_PLAN":                {"the workspace changed while the command was prepared", "Run the command again."},
	"WORKSPACE_BUSY":            {"another command works with this workspace", "Wait until it ends and run the command again."},
	"WORKSPACE_NEWER":           {"a newer version of XrayKeeper changed this workspace", "Update XrayKeeper on this computer."},
	"COPY_NOT_RECOGNIZED":       {"this is not a copy of a workspace", "Give the file that `xraykeeper workspace export` made; its name ends with .xkcopy."},
	"COPY_PASSWORD_WRONG":       {"the password does not open the file", "Use the password that was set when the file was made. It cannot be reset. If you are sure of it, the start of the file is damaged: use another copy."},
	"COPY_DAMAGED":              {"the file is damaged or not complete", "Copy it again from where you keep it, or use another copy."},
	"OPERATION_UNAVAILABLE":     {"this version cannot do that", "Update XrayKeeper on this computer."},
	"RUNTIME_ASSET_UNAVAILABLE": {"this build has no programs for the server", "Use a released build, or set `XRAYKEEPER_AGENT_BINARY` and `XRAYKEEPER_TELEGRAM_BOT_BINARY`."},
	"TOOL_UNAVAILABLE":          {"the diagnostic tool is not installed", "Run `xraykeeper observe install`."},
}

// Lookup returns the text of a code.
func Lookup(code string) (Text, bool) {
	t, ok := texts[code]
	return t, ok
}

// Code returns the code of err: its own, or the one that is its whole message.
func Code(err error) string {
	var coded interface{ Code() string }
	if errors.As(err, &coded) {
		return coded.Code()
	}
	return find(err)
}

func find(err error) string {
	if err == nil {
		return ""
	}
	if _, ok := texts[err.Error()]; ok {
		return err.Error()
	}
	switch e := err.(type) {
	case interface{ Unwrap() error }:
		return find(e.Unwrap())
	case interface{ Unwrap() []error }:
		for _, inner := range e.Unwrap() {
			if code := find(inner); code != "" {
				return code
			}
		}
	}
	return ""
}

// Message returns the text of err with the cause in place of a bare code.
func Message(err error) string {
	message, code := err.Error(), Code(err)
	if text, ok := texts[code]; ok {
		message = strings.ReplaceAll(message, code, text.Cause)
	}
	return message
}

// Format returns the text of err for a person: what happened, what to do next, and the code.
func Format(err error) string {
	code := Code(err)
	if text, ok := texts[code]; ok {
		return "Error: " + Message(err) + "\nNext: " + text.Next + "\nCode: " + code
	}
	return "Error: " + Message(err)
}
