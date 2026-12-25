package cli

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"xraykeeper/internal/defaults"
	"xraykeeper/internal/deploy"
	"xraykeeper/internal/model"
	"xraykeeper/internal/util"
)

// newServerAddCmd builds the `server add` command that registers a server in local state.
func (a *App) newServerAddCmd() *cobra.Command {
	var add struct {
		name             string
		role             string
		proxyPreset      string
		host             string
		domain           string
		country          string
		sshUser          string
		sshPort          int
		identityFile     string
		knownHosts       string
		trustFingerprint string
		strict           bool
		xrayVersion      string
		realitySNI       string
		realityTGT       string
		minClientVersion string
		privateKey       string
		publicKey        string
		shortID          string
	}
	addCmd := &cobra.Command{
		Use:   "add",
		Short: "Register a server in local state",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := util.RequireNonEmpty("name", add.name); err != nil {
				return err
			}
			if err := util.RequireNonEmpty("host", add.host); err != nil {
				return err
			}
			if err := util.RequireNonEmpty("domain", add.domain); err != nil {
				return err
			}
			add.role = model.NormalizeServerRole(add.role)
			if add.role == "" {
				return fmt.Errorf("role must be %q or %q", model.ServerRoleVPN, model.ServerRoleProxy)
			}
			minClientVersion, err := parseRealityMinClientVersion(add.minClientVersion)
			if err != nil {
				return err
			}
			country, err := parseCountry(add.country)
			if err != nil {
				return err
			}
			existingServers, err := a.listEnabledServersByRole(add.role)
			if err != nil {
				return err
			}
			if len(existingServers) > 0 {
				if err := ensureRealityParityForServers(existingServers); err != nil {
					return err
				}
				if add.role == model.ServerRoleVPN {
					if err := ensureVLESSEncryptionParityForServers(existingServers); err != nil {
						return err
					}
				}
				if _, err := a.canonicalGlobalUsers(); err != nil {
					return err
				}
				baseline := existingServers[0]
				if !cmd.Flags().Changed("reality-min-client-version") {
					minClientVersion = baseline.RealityMinClientVersion
				}
				if !cmd.Flags().Changed("reality-private-key") {
					add.privateKey = baseline.RealityPrivateKey
				}
				if !cmd.Flags().Changed("reality-public-key") {
					add.publicKey = baseline.RealityPublicKey
				}
				if !cmd.Flags().Changed("reality-short-id") {
					add.shortID = baseline.RealityShortIDs
				}
				if !cmd.Flags().Changed("reality-server-name") {
					add.realitySNI = baseline.RealityServerName
				}
				if !cmd.Flags().Changed("reality-target") {
					add.realityTGT = baseline.RealityTarget
				}
				if cmd.Flags().Changed("reality-private-key") && strings.TrimSpace(add.privateKey) != strings.TrimSpace(baseline.RealityPrivateKey) {
					return fmt.Errorf("reality-private-key must match existing cluster baseline (%s)", baseline.Name)
				}
				if cmd.Flags().Changed("reality-public-key") && strings.TrimSpace(add.publicKey) != strings.TrimSpace(baseline.RealityPublicKey) {
					return fmt.Errorf("reality-public-key must match existing cluster baseline (%s)", baseline.Name)
				}
				if cmd.Flags().Changed("reality-short-id") && strings.TrimSpace(add.shortID) != strings.TrimSpace(baseline.RealityShortIDs) {
					return fmt.Errorf("reality-short-id must match existing cluster baseline (%s)", baseline.Name)
				}
				if cmd.Flags().Changed("reality-server-name") && strings.TrimSpace(add.realitySNI) != strings.TrimSpace(baseline.RealityServerName) {
					return fmt.Errorf("reality-server-name must match existing cluster baseline (%s)", baseline.Name)
				}
				if cmd.Flags().Changed("reality-target") && strings.TrimSpace(add.realityTGT) != strings.TrimSpace(baseline.RealityTarget) {
					return fmt.Errorf("reality-target must match existing cluster baseline (%s)", baseline.Name)
				}
			} else {
				if (add.privateKey == "") != (add.publicKey == "") {
					return fmt.Errorf("reality-private-key and reality-public-key must be provided together")
				}
				if add.privateKey == "" && add.publicKey == "" {
					priv, pub, err := generateX25519Pair()
					if err != nil {
						return err
					}
					add.privateKey = priv
					add.publicKey = pub
				}
				if strings.TrimSpace(add.shortID) == "" {
					add.shortID = randomShortID()
				}
			}
			if add.trustFingerprint != "" {
				pinned, err := a.trustServerHost(cmd, add.host, add.sshPort, add.trustFingerprint)
				if err != nil {
					return err
				}
				add.knownHosts = pinned
				add.strict = true
			}
			srv := &model.Server{
				Name:                    add.name,
				Role:                    add.role,
				ProxyPreset:             add.proxyPreset,
				Host:                    add.host,
				Domain:                  add.domain,
				SSHUser:                 add.sshUser,
				SSHPort:                 add.sshPort,
				SSHIdentityFile:         add.identityFile,
				SSHKnownHostsFile:       add.knownHosts,
				SSHStrictHostKey:        add.strict,
				XrayVersion:             normalizeXrayVersionTag(add.xrayVersion),
				RealityPrivateKey:       add.privateKey,
				RealityPublicKey:        add.publicKey,
				RealityShortIDs:         add.shortID,
				RealityServerName:       add.realitySNI,
				RealityTarget:           add.realityTGT,
				RealityMinClientVersion: minClientVersion,
				Country:                 country,
				CountryManual:           strings.TrimSpace(add.country) != "",
				Enabled:                 true,
			}
			if add.role == model.ServerRoleVPN {
				for _, existing := range existingServers {
					if strings.TrimSpace(existing.VLESSClientEncryption) == "" {
						continue
					}
					srv.VLESSClientEncryption = existing.VLESSClientEncryption
					srv.VLESSServerDecryption = existing.VLESSServerDecryption
					break
				}
			}
			if err := a.store.AddServer(a.ctx, srv); err != nil {
				return err
			}
			if err := a.materializeCanonicalUsersOnServer(*srv); err != nil {
				return fmt.Errorf("seed global users for %s: %w", srv.Name, err)
			}
			a.log().Info("server registered", "server", srv.Name, "host", srv.Host, "domain", srv.Domain, "xray_version", srv.XrayVersion)
			fmt.Fprintf(a.output(), "server added: %s (id=%d role=%s)\n", srv.Name, srv.ID, srv.NormalizedRole())
			if srv.IsProxy() {
				fmt.Fprintf(a.output(), "proxy preset: %s\n", srv.NormalizedProxyPreset())
			}
			printRealityMinClientVersion(srv.RealityMinClientVersion, a.output())
			fmt.Fprintf(a.output(), "reality public key: %s\n", srv.RealityPublicKey)
			fmt.Fprintf(a.output(), "reality short id: %s\n", srv.RealityShortIDs)
			if srv.ProxyServiceUUID != "" {
				fmt.Fprintf(a.output(), "proxy service uuid: %s\n", srv.ProxyServiceUUID)
			}
			return nil
		},
	}
	addCmd.Flags().StringVar(&add.name, "name", "", "server name")
	addCmd.Flags().StringVar(&add.role, "role", model.ServerRoleVPN, "Server role: vpn|proxy")
	addCmd.Flags().StringVar(&add.proxyPreset, "proxy-preset", "", "Proxy routing preset for role=proxy: "+model.SupportedProxyPresetsText()+" (default: ru)")
	addCmd.Flags().StringVar(&add.host, "host", "", "server IP or hostname")
	addCmd.Flags().StringVar(&add.country, "country", "", "Two-letter country code whose flag client profiles show, or none (default: detected on the first deploy)")
	addCmd.Flags().StringVar(&add.domain, "domain", "", "server domain for clients")
	addCmd.Flags().StringVar(&add.sshUser, "ssh-user", os.Getenv("USER"), "SSH user")
	addCmd.Flags().IntVar(&add.sshPort, "ssh-port", 22, "SSH port")
	addCmd.Flags().StringVar(&add.identityFile, "ssh-identity", filepath.Join(util.HomeDir(), ".ssh", "id_rsa"), "SSH private key path")
	addCmd.Flags().StringVar(&add.knownHosts, "ssh-known-hosts", filepath.Join(util.HomeDir(), ".ssh", "known_hosts"), "SSH known_hosts path")
	addCmd.Flags().BoolVar(&add.strict, "ssh-strict-host-key", true, "Enable strict SSH host key checking")
	addCmd.Flags().StringVar(&add.xrayVersion, "xray-version", defaults.DefaultXrayVersion, "Pinned Xray version")
	addCmd.Flags().StringVar(&add.realitySNI, "reality-server-name", defaults.DefaultRealityServerName, "REALITY serverName")
	addCmd.Flags().StringVar(&add.realityTGT, "reality-target", defaults.DefaultRealityTarget, "REALITY target")
	addCmd.Flags().StringVar(&add.privateKey, "reality-private-key", "", "REALITY private key")
	addCmd.Flags().StringVar(&add.publicKey, "reality-public-key", "", "REALITY public key")
	addCmd.Flags().StringVar(&add.minClientVersion, "reality-min-client-version", "", "REALITY minimum client version (x.y.z or default); inherits from the first enabled server of the same role")
	addCmd.Flags().StringVar(&add.shortID, "reality-short-id", "", "REALITY short ID (hex)")
	addCmd.Flags().StringVar(&add.trustFingerprint, "trust-fingerprint", "", "Explicitly reviewed SHA256 SSH host fingerprint")
	_ = addCmd.MarkFlagRequired("name")
	_ = addCmd.MarkFlagRequired("host")
	_ = addCmd.MarkFlagRequired("domain")
	return addCmd
}

// newServerSetRealityTargetCmd updates the REALITY target and SNI in local state.
// The runtime is changed only by a subsequent deploy, so operators can inspect the diff first.
func (a *App) newServerSetRealityTargetCmd() *cobra.Command {
	var serverName string
	cmd := &cobra.Command{
		Use:   "set-reality-target <server> <target>",
		Short: "Set REALITY target and SNI in local state",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			target, targetHost, err := normalizeRealityTarget(args[1])
			if err != nil {
				return err
			}
			sni := strings.TrimSpace(serverName)
			if sni == "" {
				sni = targetHost
			}
			if err := validateRealityServerName(sni); err != nil {
				return err
			}
			srv, err := a.store.GetServerByName(a.ctx, strings.TrimSpace(args[0]))
			if err != nil {
				return err
			}
			previousTarget := srv.RealityTarget
			previousSNI := srv.RealityServerName
			srv.RealityTarget = target
			srv.RealityServerName = sni
			if err := a.store.UpdateServer(a.ctx, srv); err != nil {
				return err
			}
			a.log().Info("reality target updated", "server", srv.Name, "previous_target", previousTarget, "target", target, "previous_server_name", previousSNI, "server_name", sni)
			fmt.Fprintf(a.output(), "server %s REALITY target: %s -> %s\n", srv.Name, previousTarget, target)
			fmt.Fprintf(a.output(), "server %s REALITY serverName: %s -> %s\n", srv.Name, previousSNI, sni)
			fmt.Fprintln(a.output(), "redeploy the server, then generate new REALITY links; existing links use the previous target/SNI")
			return nil
		},
	}
	cmd.Flags().StringVar(&serverName, "server-name", "", "REALITY SNI/serverName (defaults to target host)")
	return cmd
}

func normalizeRealityTarget(raw string) (string, string, error) {
	target := strings.TrimSpace(raw)
	if target == "" {
		return "", "", errors.New("REALITY target is required; use a hostname or host:443")
	}
	if strings.Contains(target, "://") || strings.ContainsAny(target, " \t\r\n") {
		return "", "", fmt.Errorf("invalid REALITY target %q; use a hostname or host:443, without a URL scheme or spaces", raw)
	}
	host := target
	port := 443
	if strings.HasPrefix(target, "[") || strings.Count(target, ":") > 0 {
		parsedHost, parsedPort, err := net.SplitHostPort(target)
		if err != nil {
			return "", "", fmt.Errorf("invalid REALITY target %q; use a hostname or host:443", raw)
		}
		host = parsedHost
		port, err = strconv.Atoi(parsedPort)
		if err != nil || port < 1 || port > 65535 {
			return "", "", fmt.Errorf("invalid REALITY target port in %q; expected 1-65535", raw)
		}
	}
	host = strings.TrimSpace(host)
	if err := validateRealityServerName(host); err != nil {
		return "", "", fmt.Errorf("invalid REALITY target host: %w", err)
	}
	return net.JoinHostPort(host, strconv.Itoa(port)), host, nil
}

func validateRealityServerName(raw string) error {
	name := strings.TrimSpace(raw)
	if name == "" {
		return errors.New("REALITY serverName is required")
	}
	if strings.ContainsAny(name, " \t\r\n") || strings.Contains(name, "*") || strings.Contains(name, "/") {
		return fmt.Errorf("invalid REALITY serverName %q; use a concrete hostname without wildcards, spaces, or paths", raw)
	}
	if net.ParseIP(name) != nil {
		return fmt.Errorf("invalid REALITY serverName %q; use the TLS hostname, not an IP address", raw)
	}
	return nil
}

// newServerInitCmd builds the `server init` command that bootstraps Docker and deploys the stack.
func (a *App) newServerInitCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "init <server>",
		Short: "Bootstrap docker/compose and deploy stack to remote server",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			srv, err := a.store.GetServerByName(a.ctx, args[0])
			if err != nil {
				return err
			}
			cmd.SilenceUsage = true
			if err := a.requireServerReady(*srv); err != nil {
				return err
			}
			a.log().Info("initializing server", "server", srv.Name, "host", srv.Host)
			return a.initOrDeployServer(*srv, true)
		},
	}
	cmd.Flags().BoolVar(&a.allowEmptyDelivery, "allow-empty-delivery", false, "Install even when the saved subscriptions cannot be copied to a host that has none")
	return cmd
}

// newServerListCmd builds the `server list` command.
func (a *App) newServerListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List registered servers",
		RunE: func(cmd *cobra.Command, args []string) error {
			servers, err := a.store.ListServers(a.ctx)
			if err != nil {
				return err
			}
			if len(servers) == 0 {
				fmt.Fprintln(a.output(), "no servers")
				return nil
			}
			fmt.Fprintln(a.output(), renderServerListTable(servers))
			return nil
		},
	}
}

// newServerSetXrayVersionCmd builds the `server set-xray-version` command that pins the Xray version in local state.
func (a *App) newServerSetXrayVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "set-xray-version <server> <version>",
		Short: "Set pinned Xray version in local state",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			serverName := strings.TrimSpace(args[0])
			version := normalizeXrayVersionTag(strings.TrimSpace(args[1]))
			if version == "" {
				return errors.New("version is required")
			}
			srv, err := a.store.GetServerByName(a.ctx, serverName)
			if err != nil {
				return err
			}
			prev := srv.XrayVersion
			srv.XrayVersion = version
			if err := a.store.UpdateServer(a.ctx, srv); err != nil {
				return err
			}
			a.log().Info("xray version pin updated", "server", srv.Name, "previous", prev, "current", srv.XrayVersion)
			fmt.Fprintf(a.output(), "server %s xray version: %s -> %s\n", srv.Name, prev, srv.XrayVersion)
			return nil
		},
	}
}

// newServerStatusCmd builds the `server status` command that shows remote compose status.
func (a *App) newServerStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status <server>",
		Short: "Show remote compose status",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			srv, err := a.store.GetServerByName(a.ctx, args[0])
			if err != nil {
				return err
			}
			runner := a.newRunner("server.status")
			a.log().Debug("requesting remote status", "server", srv.Name, "host", srv.Host)
			text, err := deploy.RemoteStatus(a.ctx, runner, sshFromServer(*srv))
			if err != nil {
				return fmt.Errorf("status server %s on %s: %w", srv.Name, srv.Host, err)
			}
			fmt.Fprintln(a.output(), text)
			return nil
		},
	}
}
