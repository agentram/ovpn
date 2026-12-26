package cli

import (
	"bufio"
	"cmp"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"xraykeeper/internal/certificate"
	"xraykeeper/internal/deploy"
	"xraykeeper/internal/doctor"
	"xraykeeper/internal/model"
	"xraykeeper/internal/ssh"
)

const (
	// letsEncryptTerms lists the current agreement; the exact document is saved with the settings.
	letsEncryptTerms = "https://letsencrypt.org/repository/"
	// certificateProgram starts the name of the copy of the agent that gets the certificate. It is
	// sent for each attempt, so this also works before the first installation, and removed afterwards.
	certificateProgram = ".xraykeeper-agent-"

	certificateFactsSeconds = 20
	certificateIssueSeconds = 180
)

type certificateOptions struct {
	acceptTerms, replace, ignoreDNS bool
	directory, directoryCA          string
}

func (a *App) newServerCertificateCmd() *cobra.Command {
	var options certificateOptions
	cmd := &cobra.Command{
		Use:   "certificate <server>",
		Short: "Get a TLS certificate for the domain of a server and keep it valid",
		Long: `Get a TLS certificate for the domain of a server. The TLS profile,
Hysteria2 and subscriptions need one.

The certificate comes from Let's Encrypt, which connects to port 80 of the server to check the domain.
The server renews it by itself while one of these profiles is on. The private key never leaves the server.
A certificate that XrayKeeper did not get, for example from Ansible, stays as it is.`,
		Example: "  xraykeeper server certificate main\n  xraykeeper server certificate main --accept-terms",
		Args:    cobra.ExactArgs(1),
	}
	// The command itself runs as an operation, which cannot ask. An answer other than yes leaves the
	// flag as it is, and the command then says what is missing.
	cmd.PreRun = func(cmd *cobra.Command, args []string) {
		if a.internal || a.dryRun || options.acceptTerms {
			return
		}
		srv, err := a.store.GetServerByName(a.ctx, args[0])
		if err != nil {
			return
		}
		if plan, err := a.planCertificate(*srv, options); err == nil && plan.needsTerms && askTerms(a.output(), plan.directory) {
			_ = cmd.Flags().Set("accept-terms", "true")
		}
	}
	cmd.RunE = func(_ *cobra.Command, args []string) error {
		srv, err := a.store.GetServerByName(a.ctx, args[0])
		if err != nil {
			return err
		}
		return a.serverCertificate(*srv, options)
	}
	cmd.Flags().BoolVar(&options.acceptTerms, "accept-terms", false, "Agree to the terms of the certificate authority (Let's Encrypt: "+letsEncryptTerms+")")
	cmd.Flags().BoolVar(&options.replace, "replace", false, "Get a new certificate with a new key now, also in place of one that XrayKeeper did not get")
	cmd.Flags().BoolVar(&options.ignoreDNS, "ignore-dns", false, "Try although this computer sees another address for the domain")
	cmd.Flags().StringVar(&options.directory, "directory", "", "ACME directory URL of another authority (default: Let's Encrypt)")
	cmd.Flags().StringVar(&options.directoryCA, "directory-ca", "", "PEM file with the root certificate of a private authority")
	return cmd
}

// askTerms asks the operator once. Tests replace it.
var askTerms = func(out io.Writer, directory string) bool {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return false
	}
	fmt.Fprintln(out, termsText(directory))
	fmt.Fprint(out, "Do you accept these terms? [yes/no]: ")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	return slices.Contains([]string{"y", "yes"}, strings.ToLower(strings.TrimSpace(line)))
}

func termsText(directory string) string {
	const public = "The domain will be visible in public lists of certificates."
	if directory == certificate.LetsEncrypt {
		return "The certificate comes from Let's Encrypt, a free authority. Its terms: " + letsEncryptTerms + "\n" + public
	}
	host := directory
	if u, err := url.Parse(directory); err == nil && u.Host != "" {
		host = u.Host
	}
	return "The certificate comes from the authority at " + host + ". Read its terms first.\n" + public
}

// certificateFacts is what the server has. Everything in it is public.
type certificateFacts struct {
	chain    []byte
	keyHash  string                // see certificate.KeyHash; "missing" without a key, empty when not known
	settings *certificate.Settings // nil: XrayKeeper never got a certificate for this server
	status   certificate.Status
	renewer  string            // state of the renewal container, empty without one
	served   *x509.Certificate // what 443/tcp shows with the TLS profile; nil when it was not read
	// servesNone: port 443 answers without any certificate.
	servesNone bool
}

// managed reports whether XrayKeeper got the certificate that is on the server now.
func (f certificateFacts) managed() bool { return f.settings.Manages(f.chain) }

// keyFits is also true when the server could not tell.
func (f certificateFacts) keyFits() bool {
	leaf, err := certificate.ParseLeaf(f.chain)
	return err != nil || f.keyHash == "" || f.keyHash == certificate.KeyHash(leaf)
}

// serves reports whether Xray shows a certificate that apps accept.
func (f certificateFacts) serves(domain string, now time.Time) bool {
	return f.served != nil && now.Before(f.served.NotAfter) && f.served.VerifyHostname(domain) == nil
}

// usable reports whether the files on the server are a certificate that apps accept.
func (f certificateFacts) usable(domain string, now time.Time) bool {
	leaf, err := certificate.ParseLeaf(f.chain)
	return err == nil && now.Before(leaf.NotAfter) && leaf.VerifyHostname(domain) == nil && f.keyFits()
}

// The private key stays on the server: only a hash of its public half is printed.
const certificateKeyScript = `if ! sudo -n test -s "$d/` + certificate.KeyFile + `"; then echo CERT_KEY=missing; elif command -v openssl >/dev/null; then echo "CERT_KEY=$(sudo -n openssl pkey -in "$d/` + certificate.KeyFile + `" -pubout -outform DER 2>/dev/null | sha256sum | cut -d' ' -f1)"; fi`

func certificateFactsCommand(domain string, served bool) string {
	script := []string{
		"set -u",
		"d=" + shellQuote(deploy.RemoteCertDir),
		`sudo -n true || exit 1`,
		`show() { echo "$1=$(sudo -n cat "$2" 2>/dev/null | base64 | tr -d '\n')"; }`,
		`show CERT_CHAIN "$d/` + certificate.ChainFile + `"`,
		`show CERT_SETTINGS "$d/` + certificate.SettingsFile + `"`,
		`show CERT_STATUS "$d/` + certificate.StatusFile + `"`,
		certificateKeyScript,
		`echo "CERT_RENEWER=$(sudo -n docker inspect -f '{{.State.Status}}' ` + deploy.CertificateContainer + ` 2>/dev/null)"`,
	}
	if served {
		// Xray starts without a certificate when the files are bad, and then never looks at them again.
		script = append(script, `s=$(openssl s_client -connect 127.0.0.1:443 -servername `+shellQuote(domain)+` </dev/null 2>/dev/null)`,
			`case "$s" in *"no peer certificate available"*) echo CERT_NONE=1;; esac`,
			`echo "CERT_SERVED=$(echo "$s" | openssl x509 2>/dev/null | base64 | tr -d '\n')"`)
	}
	return strings.Join(append(script, "echo CERT_END=1"), "; ")
}

func (a *App) certificateFacts(runner *ssh.Runner, cfg ssh.Config, domain string, served bool) (certificateFacts, error) {
	var facts certificateFacts
	res, err := a.execRemote(runner, cfg, (certificateFactsSeconds+10)*time.Second, withRemoteTimeout(certificateFactsSeconds, certificateFactsCommand(domain, served)))
	if err != nil {
		return facts, err
	}
	kv := doctor.ParseKV(res.Stdout)
	if kv["CERT_END"] != "1" {
		return facts, errors.New("the server answered, but the check did not finish")
	}
	read := func(key string) []byte {
		raw, _ := base64.StdEncoding.DecodeString(kv[key])
		return raw
	}
	facts.chain, facts.keyHash, facts.renewer = read("CERT_CHAIN"), kv["CERT_KEY"], kv["CERT_RENEWER"]
	if raw := read("CERT_SETTINGS"); len(raw) > 0 {
		facts.settings = &certificate.Settings{}
		if err := json.Unmarshal(raw, facts.settings); err != nil {
			return facts, fmt.Errorf("read the renewal settings on the server: %w", err)
		}
	}
	_ = json.Unmarshal(read("CERT_STATUS"), &facts.status)
	facts.served, _ = certificate.ParseLeaf(read("CERT_SERVED"))
	facts.servesNone = kv["CERT_NONE"] == "1"
	return facts, nil
}

type certificatePlan struct {
	domain, directory string
	directoryCA       string // PEM
	facts             certificateFacts
	leaf              *x509.Certificate // nil without a usable certificate
	foreign           bool              // another tool got the certificate
	keep              bool              // the server has what it needs
	needsTerms        bool
}

// planCertificate reads the server and decides what has to be done. It changes nothing.
func (a *App) planCertificate(srv model.Server, options certificateOptions) (certificatePlan, error) {
	plan := certificatePlan{domain: strings.ToLower(strings.TrimSpace(srv.Domain))}
	if !domainName.MatchString(plan.domain) {
		return plan, fmt.Errorf("%s has no domain, and a certificate needs one; create a DNS record that points to %s, then run `xraykeeper server set-domain %s <domain>`", srv.Name, srv.Host, srv.Name)
	}
	if options.directory != "" {
		if u, err := url.Parse(options.directory); err != nil || u.Scheme != "https" || u.Host == "" {
			return plan, errors.New("--directory must be an https address")
		}
	}
	var err error
	plan.facts, err = a.certificateFacts(a.newRunner("server.certificate"), sshFromServer(srv), plan.domain, false)
	if err != nil {
		return plan, fmt.Errorf("read the certificate of %s: %w", srv.Name, err)
	}
	plan.leaf, _ = certificate.ParseLeaf(plan.facts.chain)
	if options.directoryCA != "" {
		pem, err := os.ReadFile(options.directoryCA)
		if err != nil {
			return plan, fmt.Errorf("read --directory-ca: %w", err)
		}
		plan.directoryCA = string(pem)
	}
	settings, now := plan.facts.settings, time.Now()
	plan.directory = cmp.Or(options.directory, certificate.LetsEncrypt)
	plan.needsTerms = true
	newAuthority := false
	if settings != nil {
		plan.directory = cmp.Or(options.directory, settings.Directory)
		plan.needsTerms = plan.directory != settings.Directory || plan.facts.status.Code == certificate.CodeTerms
		if plan.directory == settings.Directory {
			newAuthority = plan.directoryCA != "" && plan.directoryCA != settings.DirectoryCA
			plan.directoryCA = cmp.Or(plan.directoryCA, settings.DirectoryCA)
		}
	}
	plan.foreign = len(plan.facts.chain) > 0 && !plan.facts.managed()
	if plan.foreign && !options.replace {
		if !plan.facts.usable(plan.domain, now) {
			return plan, &detailedError{code: certificate.CodeNotManaged, detail: fmt.Errorf("%s has a certificate that XrayKeeper did not get, and it does not work for %s now", srv.Name, plan.domain)}
		}
		plan.keep, plan.needsTerms = true, false
		return plan, nil
	}
	plan.keep = !options.replace && !plan.needsTerms && !newAuthority && !certificate.Due(plan.facts.chain, plan.facts.keyFits(), plan.domain, now)
	return plan, nil
}

func (a *App) serverCertificate(srv model.Server, options certificateOptions) error {
	if a.dryRun {
		fmt.Fprintf(a.output(), "dry-run: would get a certificate for %s on %s and change nothing now\n", srv.Domain, srv.Name)
		return nil
	}
	if err := a.refuseOtherInstall(srv); err != nil {
		return err
	}
	plan, err := a.planCertificate(srv, options)
	if err != nil {
		return err
	}
	out := a.output()
	if plan.keep {
		if plan.foreign {
			fmt.Fprintf(out, "%s has a certificate for %s, valid until %s. XrayKeeper did not get it, so it stays as it is and whatever got it renews it.\n", srv.Name, plan.domain, day(plan.leaf.NotAfter))
		} else {
			fmt.Fprintf(out, "%s has a certificate for %s, valid until %s. The server renews it from %s.\n", srv.Name, plan.domain, day(plan.leaf.NotAfter), day(certificate.RenewAt(plan.leaf)))
		}
		a.printCertificateNext(srv, plan, false)
		return nil
	}
	if plan.needsTerms && !options.acceptTerms {
		return &detailedError{code: certificate.CodeTerms, detail: errors.New("nothing was changed, because the terms of the certificate authority are not accepted. " + termsText(plan.directory))}
	}
	if err := a.checkCertificateDomain(srv, plan.domain, options.ignoreDNS); err != nil {
		return err
	}
	result, err := a.issueCertificate(srv, plan, options)
	if err != nil {
		return err
	}
	if result.Code != "" {
		return &detailedError{code: result.Code, detail: fmt.Errorf("no certificate for %s: %s", plan.domain, result.Detail)}
	}
	fmt.Fprintf(out, "%s has a certificate for %s, valid until %s\n", srv.Name, plan.domain, day(result.NotAfter))
	if options.acceptTerms && result.Terms != "" {
		fmt.Fprintf(out, "terms that you accepted: %s\n", result.Terms)
	}
	if plan.foreign {
		fmt.Fprintf(out, "The old files stay on the server with the ending .previous. If certbot got the old certificate, end its renewal too, or it comes back:\n  sudo certbot delete --cert-name %s   (on the server)\nWith Ansible, also remove xraykeeper_camouflage_enabled from the inventory.\n", plan.domain)
	}
	a.printCertificateNext(srv, plan, true)
	return nil
}

func day(t time.Time) string { return t.UTC().Format("2006-01-02") }

// checkCertificateDomain saves an attempt at the authority, which counts the failed ones.
func (a *App) checkCertificateDomain(srv model.Server, domain string, ignore bool) error {
	found, _ := lookupHostFn(a.ctx, domain)
	if a.pointsTo(domain, srv.Host) {
		if len(found) > 1 {
			fmt.Fprintf(a.output(), "note: %s has several addresses (%s). All of them must lead to %s, also an IPv6 one, or the check can fail.\n", domain, strings.Join(found, ", "), srv.Name)
		}
		return nil
	}
	if ignore {
		return nil
	}
	seen := "has no address"
	if len(found) > 0 {
		seen = "leads to " + strings.Join(found, ", ")
	}
	return &detailedError{code: certificate.CodeDNS, detail: fmt.Errorf("%s %s, not to %s (%s)", domain, seen, srv.Name, srv.Host)}
}

func (a *App) issueCertificate(srv model.Server, plan certificatePlan, options certificateOptions) (certificate.Result, error) {
	var result certificate.Result
	args := []string{
		"certificate", "issue", "--dir", deploy.RemoteCertDir, "--site-dir", deploy.RemoteSiteDir,
		"--domain", plan.domain, "--directory", plan.directory,
	}
	if plan.directoryCA != "" {
		args = append(args, "--directory-ca", base64.StdEncoding.EncodeToString([]byte(plan.directoryCA)))
	}
	if options.acceptTerms {
		args = append(args, "--accept-terms")
	}
	if options.replace {
		args = append(args, "--replace")
	}
	program, err := a.ensureAgentBinary(srv)
	if err != nil {
		return result, err
	}
	// Each attempt has a file of its own, so one cannot remove the program of another.
	remote := deploy.RemoteCertDir + "/" + certificateProgram + strings.ToLower(rand.Text()[:8])
	if err := a.sendCertificateProgram(srv, program, remote); err != nil {
		return result, fmt.Errorf("send the program that gets the certificate to %s: %w", srv.Name, err)
	}
	for i, arg := range args {
		args[i] = shellQuote(arg)
	}
	run := fmt.Sprintf("trap 'sudo -n rm -f %[1]s' EXIT; trap 'exit 1' HUP INT TERM; sudo -n %[1]s %[2]s", remote, strings.Join(args, " "))
	res, err := a.execRemote(a.newRunner("server.certificate"), sshFromServer(srv), (certificateIssueSeconds+20)*time.Second, withRemoteTimeout(certificateIssueSeconds, run))
	if err != nil {
		return result, fmt.Errorf("get a certificate on %s: %w", srv.Name, err)
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(res.Stdout)), &result); err != nil || result.Code == "" && result.NotAfter.IsZero() {
		return result, fmt.Errorf("get a certificate on %s: the server gave no result; run the command again", srv.Name)
	}
	return result, nil
}

// sendCertificateProgram also removes the programs of attempts that were cut off. An attempt takes a
// few minutes at most, so older ones are not in use.
func (a *App) sendCertificateProgram(srv model.Server, program, remote string) error {
	script := fmt.Sprintf("set -e; sudo install -d -m 0750 -o root -g %d %[2]s; sudo find %[2]s -maxdepth 1 -name '%[3]s*' -mmin +10 -exec rm -f {} +; sudo install -m 0700 -o root -g root \"$%[4]s\" %[5]s",
		deploy.XrayRuntimeGID, deploy.RemoteCertDir, certificateProgram, ssh.UploadVar, remote)
	cfg := sshFromServer(srv)
	if a.remoteFileHook != nil {
		return a.remoteFileHook(cfg, program, script)
	}
	ctx, cancel := ssh.TimeoutCtx(a.ctx, 15*time.Minute)
	defer cancel()
	_, err := a.newRunner("server.certificate").ExecFile(ctx, cfg, program, script)
	return err
}

// printCertificateNext names the commands that are still missing for the certificate to be used
// and renewed.
func (a *App) printCertificateNext(srv model.Server, plan certificatePlan, issued bool) {
	out := a.output()
	install := "deploy"
	if srv.LastDeployAt == nil {
		install = "server init"
	}
	switch {
	case !srv.UsesCertificate():
		fmt.Fprintf(out, "next: xraykeeper server profile switch %s %s\n      xraykeeper %s %s\n", srv.Name, model.TransportProfileTLSSelfSNIWeb, install, srv.Name)
		if !srv.IsProxy() {
			fmt.Fprintf(out, "To add Hysteria2 instead and keep the other profiles: xraykeeper server profile enable %s %s\n", srv.Name, model.TransportProfileHysteria2)
		}
		if usesRealityTarget(srv) && srv.LastDeployAt != nil {
			fmt.Fprintln(out, "The TLS profile takes the place of REALITY on port 443: links with REALITY stop working, subscriptions update themselves.")
		}
	case srv.LastDeployAt == nil:
		fmt.Fprintf(out, "next: xraykeeper server init %s\n", srv.Name)
	case (issued || !plan.foreign) && plan.facts.renewer != "running":
		fmt.Fprintf(out, "next: xraykeeper deploy %s (it starts the automatic renewal)\n", srv.Name)
	case issued && (plan.leaf == nil || !plan.facts.keyFits()):
		// An Xray that started with bad files runs without a certificate and never reads them again.
		fmt.Fprintf(out, "next: xraykeeper restart %s\n", srv.Name)
	case issued:
		fmt.Fprintf(out, "Xray takes the new certificate within an hour; `xraykeeper restart %s` does it now.\n", srv.Name)
	}
}

func (a *App) printCertificateNote(srv model.Server, profile string) {
	if profile == model.TransportProfileTLSSelfSNIWeb || profile == model.TransportProfileHysteria2 {
		fmt.Fprintf(a.output(), "this profile needs a certificate on the server; `xraykeeper server certificate %s` gets one if it is missing\n", srv.Name)
	}
}

// renewsCertificate asks the server whether XrayKeeper got its certificate. The answer stays on the
// server, next to the key that it is about: a server that was reinstalled or restored tells the truth.
func (a *App) renewsCertificate(srv model.Server) (bool, error) {
	if !srv.UsesCertificate() || a.dryRun || a.offlineSSH {
		return false, nil
	}
	facts, err := a.certificateFacts(a.newRunner("server.certificate"), sshFromServer(srv), srv.Domain, false)
	if err != nil {
		return false, fmt.Errorf("check who renews the certificate of %s: %w", srv.Name, err)
	}
	return facts.managed(), nil
}

const certificateCheckName = "TLS certificate"

// checkCertificate warns while there is still time to act: automatic renewals start earlier than
// this check complains.
func (a *App) checkCertificate(runner *ssh.Runner, cfg ssh.Config, srv model.Server) doctor.Check {
	domain := strings.ToLower(strings.TrimSpace(srv.Domain))
	facts, err := a.certificateFacts(runner, cfg, domain, usesSelfSNIProfile(srv))
	if err != nil {
		return doctor.Check{
			Name: certificateCheckName, Status: doctor.StatusWarn, Message: "the certificate could not be read",
			Details: []string{err.Error()}, Hint: "Rerun `xraykeeper doctor " + srv.Name + "`.",
		}
	}
	return judgeCertificate(srv, domain, facts, time.Now())
}

func judgeCertificate(srv model.Server, domain string, facts certificateFacts, now time.Time) doctor.Check {
	managed := facts.managed()
	again := fmt.Sprintf("Run `xraykeeper server certificate %s`.", srv.Name)
	if !managed {
		again = fmt.Sprintf("Renew it where it comes from: for Ansible run the security playbook again and look at `sudo certbot renew --dry-run` on the server. Or let XrayKeeper take over with `xraykeeper server certificate %s --replace`.", srv.Name)
	}
	check := doctor.Check{Name: certificateCheckName, Status: doctor.StatusPass, Details: []string{fmt.Sprintf("renewed_by_xraykeeper=%t", managed)}}
	bad := func(status doctor.Status, message, hint string) doctor.Check {
		check.Status, check.Message, check.Hint = status, message, hint
		return check
	}
	if len(facts.chain) == 0 {
		return bad(doctor.StatusFail, "the server has no certificate for its domain", fmt.Sprintf("Run `xraykeeper server certificate %s`, then `xraykeeper deploy %s`.", srv.Name, srv.Name))
	}
	leaf, err := certificate.ParseLeaf(facts.chain)
	if err != nil {
		return bad(doctor.StatusFail, "the certificate file is damaged", again)
	}
	check.Details = append(check.Details, "valid_until="+leaf.NotAfter.UTC().Format(time.RFC3339))
	reload := fmt.Sprintf("Run `xraykeeper restart %[1]s`, or `xraykeeper deploy %[1]s` if you just changed the profile.", srv.Name)
	left := int(leaf.NotAfter.Sub(now).Hours() / 24)
	renewal := ""
	if !managed && facts.settings != nil {
		check.Details = append(check.Details, "another program put its certificate over the one of XrayKeeper, and has to renew it")
	}
	if managed {
		check.Details = append(check.Details, "renewal_service="+cmp.Or(facts.renewer, "missing"))
		if facts.status.Code != "" {
			renewal = "; the last renewal failed"
			check.Details = append(check.Details, "last_renewal="+facts.status.Code+": "+facts.status.Detail)
		}
	}
	switch {
	case !now.Before(leaf.NotAfter):
		return bad(doctor.StatusFail, "the certificate ended on "+day(leaf.NotAfter)+", so apps and browsers refuse the server"+renewal, again)
	case leaf.VerifyHostname(domain) != nil:
		return bad(doctor.StatusFail, "the certificate is not for "+domain, again)
	case !facts.keyFits():
		return bad(doctor.StatusFail, "the private key does not belong to the certificate, so a restart of Xray cuts everyone off", again)
	case facts.servesNone:
		return bad(doctor.StatusFail, "the certificate on the disk is good, but Xray runs without one", reload)
	case facts.served != nil && !facts.serves(domain, now):
		return bad(doctor.StatusFail, "the certificate on the disk is good, but Xray still shows one that ended or is for another domain", reload)
	case !now.Before(certificate.WarnAt(leaf)):
		return bad(doctor.StatusWarn, fmt.Sprintf("the certificate ends in %d days and was not renewed%s", left, renewal), again)
	case renewal != "":
		return bad(doctor.StatusWarn, fmt.Sprintf("the last renewal of the certificate failed; it is valid for %d more days, and the server tries again", left), again)
	case managed && facts.renewer != "running":
		return bad(doctor.StatusWarn, "nothing renews the certificate, because the renewal service does not run", fmt.Sprintf("Run `xraykeeper deploy %s`.", srv.Name))
	case facts.served != nil && !facts.served.Equal(leaf) && now.Sub(leaf.NotBefore) > 4*time.Hour:
		// Xray looks for a new file every hour, and authorities date certificates an hour back.
		return bad(doctor.StatusWarn, "Xray still shows an older certificate, valid until "+day(facts.served.NotAfter), fmt.Sprintf("Run `xraykeeper restart %s`.", srv.Name))
	}
	check.Message = fmt.Sprintf("the certificate for %s is valid for %d more days", domain, left)
	return check
}
