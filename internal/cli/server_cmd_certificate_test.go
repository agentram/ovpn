package cli

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/certificate"
	"xraykeeper/internal/deploy"
	"xraykeeper/internal/doctor"
	"xraykeeper/internal/errtext"
	"xraykeeper/internal/model"
	"xraykeeper/internal/ssh"
)

// testChain returns a certificate that starts and ends at these distances from now.
func testChain(domain string, from, to time.Duration) []byte {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), DNSNames: []string{domain},
		NotBefore: time.Now().Add(from), NotAfter: time.Now().Add(to),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		panic(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		panic(err)
	}
	chain := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	testKeys[string(chain)] = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})
	return chain
}

// testKeys has the private keys of testChain. Tests of this package do not run in parallel.
var testKeys = map[string][]byte{}

// certificateServer runs the commands for a server in a local shell: sudo sends /opt/xraykeeper to
// a temporary directory, and the program that gets the certificate only notes its arguments.
type certificateServer struct {
	app    *App
	root   string
	issued string // arguments of the last attempt
	answer certificate.Result
	out    strings.Builder
}

func newCertificateServer(t *testing.T) *certificateServer {
	t.Helper()
	s := &certificateServer{app: newTestAppWithServer(t, false), root: t.TempDir()}
	s.app.writer, s.app.internal = &s.out, true
	if err := os.MkdirAll(filepath.Join(s.root, "certs", certificate.StateDir), 0o755); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	t.Setenv("XRAYKEEPER_AGENT_BINARY", filepath.Join(bin, "xraykeeper-agent"))
	sudo := "#!/bin/sh\n[ \"$1\" = -n ] && shift\nfor a; do shift; set -- \"$@\" \"$(printf %s \"$a\" | sed 's#^" + deploy.RemoteDir + "#" + s.root + "#')\"; done\nexec \"$@\"\n"
	docker := "#!/bin/sh\n[ -f '" + s.root + "/running' ] && echo running\n"
	for name, script := range map[string]string{"sudo": sudo, "docker": docker, "xraykeeper-agent": "#!/bin/sh\n"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s.app.remoteExecHook = func(_ ssh.Config, _ time.Duration, command string) (ssh.Result, error) {
		if strings.Contains(command, certificateProgram) {
			s.issued = command
			raw, err := json.Marshal(s.answer)
			return ssh.Result{Stdout: string(raw)}, err
		}
		run := exec.Command("sh", "-c", command)
		run.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, err := run.Output()
		return ssh.Result{Stdout: string(out)}, err
	}
	s.app.remoteFileHook = func(ssh.Config, string, string) error { return nil }
	previous := lookupHostFn
	lookupHostFn = func(context.Context, string) ([]string, error) { return []string{"127.0.0.1"}, nil }
	t.Cleanup(func() { lookupHostFn = previous })
	s.answer = certificate.Result{NotAfter: time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC), Terms: "https://ca.example.test/terms-v1"}
	return s
}

func (s *certificateServer) server(t *testing.T) model.Server {
	t.Helper()
	srv, err := s.app.store.GetServerByName(s.app.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	return *srv
}

func (s *certificateServer) write(t *testing.T, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(s.root, "certs", name), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func (s *certificateServer) manage(t *testing.T, directory string) {
	t.Helper()
	settings := certificate.Settings{Domain: "example.com", Directory: directory, DirectoryCA: "ROOT"}
	if chain, err := os.ReadFile(filepath.Join(s.root, "certs", certificate.ChainFile)); err == nil {
		settings.Leaf = leafHash(t, chain)
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	s.write(t, certificate.SettingsFile, raw)
}

func leafHash(t *testing.T, chain []byte) string {
	t.Helper()
	leaf, err := certificate.ParseLeaf(chain)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(leaf.Raw))
}

// put places a certificate and its key as the server has them.
func (s *certificateServer) put(t *testing.T, chain []byte) {
	t.Helper()
	s.write(t, certificate.ChainFile, chain)
	s.write(t, certificate.KeyFile, testKeys[string(chain)])
}

func (s *certificateServer) run(t *testing.T, args ...string) error {
	t.Helper()
	s.issued = ""
	s.out.Reset()
	cmd := s.app.newServerCertificateCmd()
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	cmd.SetArgs(append([]string{"main"}, args...))
	return cmd.Execute()
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var coded interface{ Code() string }
	if !errors.As(err, &coded) || coded.Code() != code {
		t.Fatalf("got %v, want %s", err, code)
	}
	if _, ok := errtext.Lookup(code); !ok {
		t.Errorf("%s has no text for people", code)
	}
}

func TestServerCertificateAsksForTermsFirst(t *testing.T) {
	s := newCertificateServer(t)
	err := s.run(t)
	wantCode(t, err, certificate.CodeTerms)
	if s.issued != "" || !strings.Contains(err.Error(), letsEncryptTerms) {
		t.Fatalf("issued %q, error %v", s.issued, err)
	}
	if err := s.run(t, "--accept-terms"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--accept-terms", certificate.LetsEncrypt, "example.com"} {
		if !strings.Contains(s.issued, want) {
			t.Errorf("the server was not told %s: %s", want, s.issued)
		}
	}
	for _, want := range []string{"valid until 2027-03-01", "https://ca.example.test/terms-v1", "server profile switch main vless-tcp-tls-selfsni-web", "xraykeeper server init main"} {
		if !strings.Contains(s.out.String(), want) {
			t.Errorf("output does not say %q:\n%s", want, s.out.String())
		}
	}
}

func TestServerCertificateNextStepOfAnInstalledServer(t *testing.T) {
	s := newCertificateServer(t)
	srv := s.server(t)
	if err := s.app.store.SetServerLastDeploy(s.app.ctx, srv.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.run(t, "--accept-terms"); err != nil {
		t.Fatal(err)
	}
	if out := s.out.String(); !strings.Contains(out, "xraykeeper deploy main") || strings.Contains(out, "server init") {
		t.Error(out)
	}
}

func TestServerCertificateRemovesItsProgram(t *testing.T) {
	s := newCertificateServer(t)
	var uploads []string
	s.app.remoteFileHook = func(_ ssh.Config, _, script string) error {
		uploads = append(uploads, script)
		return nil
	}
	for range 2 {
		if err := s.run(t, "--accept-terms", "--replace"); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(s.issued, "if command -v timeout") || !strings.Contains(s.issued, "trap ") {
			t.Errorf("the program is not removed when the time is over: %s", s.issued)
		}
	}
	if len(uploads) != 2 || uploads[0] == uploads[1] {
		t.Errorf("two attempts use the same file: %q", uploads)
	}
	if !strings.Contains(uploads[0], "-mmin +10") {
		t.Error("programs of attempts that were cut off stay on the server")
	}
}

func TestServerCertificateQuestion(t *testing.T) {
	s := newCertificateServer(t)
	s.app.internal = false
	previous := askTerms
	t.Cleanup(func() { askTerms = previous })
	asked := 0
	answer := false
	askTerms = func(io.Writer, string) bool { asked++; return answer }
	wantCode(t, s.run(t), certificate.CodeTerms)
	answer = true
	if err := s.run(t); err != nil || !strings.Contains(s.issued, "--accept-terms") {
		t.Fatalf("%v, issued %q", err, s.issued)
	}
	// A renewal with the same authority does not ask again, one with another authority does.
	s.put(t, testChain("example.com", -80*24*time.Hour, 10*24*time.Hour))
	s.manage(t, certificate.LetsEncrypt)
	if err := s.run(t); err != nil || asked != 2 || strings.Contains(s.issued, "--accept-terms") {
		t.Fatalf("%v, asked %d times, issued %q", err, asked, s.issued)
	}
	if err := s.run(t, "--directory", "https://ca.example.test/directory"); err != nil || asked != 3 {
		t.Fatalf("%v, asked %d times", err, asked)
	}
}

func TestServerCertificateLeavesOthersAlone(t *testing.T) {
	s := newCertificateServer(t)
	s.put(t, testChain("example.com", -24*time.Hour, 60*24*time.Hour))
	if err := s.run(t, "--accept-terms"); err != nil || s.issued != "" {
		t.Fatalf("%v, issued %q", err, s.issued)
	}
	if !strings.Contains(s.out.String(), "stays as it is") {
		t.Error(s.out.String())
	}
	s.put(t, testChain("example.com", -90*24*time.Hour, -time.Hour))
	wantCode(t, s.run(t, "--accept-terms"), certificate.CodeNotManaged)
	if s.issued != "" {
		t.Fatal("replaced the certificate of another tool")
	}
	if err := s.run(t, "--accept-terms", "--replace"); err != nil || !strings.Contains(s.issued, "--replace") {
		t.Fatalf("%v, issued %q", err, s.issued)
	}
	if !strings.Contains(s.out.String(), "certbot delete --cert-name example.com") {
		t.Errorf("nobody says that certbot goes on: %s", s.out.String())
	}

	// The same when another tool writes over a certificate that XrayKeeper got.
	s.put(t, testChain("example.com", -24*time.Hour, 60*24*time.Hour))
	s.manage(t, certificate.LetsEncrypt)
	s.put(t, testChain("example.com", -24*time.Hour, 60*24*time.Hour))
	if err := s.run(t); err != nil || s.issued != "" || !strings.Contains(s.out.String(), "stays as it is") {
		t.Fatalf("%v, issued %q: %s", err, s.issued, s.out.String())
	}
}

func TestServerCertificateRepairsAKeyThatDoesNotFit(t *testing.T) {
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("requires openssl")
	}
	s := newCertificateServer(t)
	s.put(t, testChain("example.com", -24*time.Hour, 89*24*time.Hour))
	s.manage(t, certificate.LetsEncrypt)
	if err := s.run(t); err != nil || s.issued != "" {
		t.Fatalf("%v, issued %q for a good certificate", err, s.issued)
	}
	srv := s.server(t)
	srv.PrimaryProfile, srv.EnabledProfiles = model.TransportProfileTLSSelfSNIWeb, model.TransportProfileTLSSelfSNIWeb
	if err := errors.Join(s.app.store.UpdateServer(s.app.ctx, &srv), s.app.store.SetServerLastDeploy(s.app.ctx, srv.ID), os.WriteFile(filepath.Join(s.root, "running"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	facts := func() doctor.Check {
		t.Helper()
		return s.app.checkCertificate(nil, ssh.Config{}, model.Server{Name: "main", Domain: "example.com"})
	}
	other := testKeys[string(testChain("example.com", -24*time.Hour, 89*24*time.Hour))]
	for name, key := range map[string][]byte{"other": other, "damaged": []byte("x"), "missing": nil} {
		s.write(t, certificate.KeyFile, key)
		if check := facts(); check.Status != doctor.StatusFail || !strings.Contains(check.Message, "private key does not belong") {
			t.Errorf("%s key: %+v", name, check)
		}
		if err := s.run(t); err != nil || s.issued == "" {
			t.Errorf("%s key: %v, not repaired", name, err)
		}
		// Xray may run without a certificate, and then it does not find the new one by itself.
		if out := s.out.String(); !strings.Contains(out, "next: xraykeeper restart main") {
			t.Errorf("%s key: %s", name, out)
		}
	}
}

func TestServerCertificateManaged(t *testing.T) {
	s := newCertificateServer(t)
	const directory = "https://ca.example.test/directory"
	s.put(t, testChain("example.com", -24*time.Hour, 89*24*time.Hour))
	s.manage(t, directory)
	if err := s.run(t); err != nil || s.issued != "" {
		t.Fatalf("%v, issued %q for a fresh certificate", err, s.issued)
	}
	// Another domain of the server needs a new certificate, from the same authority.
	s.put(t, testChain("old.example.com", -24*time.Hour, 89*24*time.Hour))
	s.manage(t, directory)
	if err := s.run(t); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.issued, directory) || !strings.Contains(s.issued, "Uk9PVA==") {
		t.Errorf("the settings of the authority are lost: %s", s.issued)
	}
	// Another root certificate of the same authority is a change too.
	s.put(t, testChain("example.com", -24*time.Hour, 89*24*time.Hour))
	s.manage(t, directory)
	root := filepath.Join(t.TempDir(), "root.pem")
	for content, change := range map[string]bool{"ROOT": false, "OTHER": true} {
		if err := os.WriteFile(root, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := s.run(t, "--directory-ca", root); err != nil || (s.issued != "") != change {
			t.Errorf("root %s: %v, issued %q", content, err, s.issued)
		}
	}
}

func TestServerCertificateErrors(t *testing.T) {
	s := newCertificateServer(t)
	lookupHostFn = func(context.Context, string) ([]string, error) { return []string{"198.51.100.7"}, nil }
	err := s.run(t, "--accept-terms")
	wantCode(t, err, certificate.CodeDNS)
	if s.issued != "" || !strings.Contains(err.Error(), "198.51.100.7") {
		t.Fatalf("issued %q, error %v", s.issued, err)
	}
	if err := s.run(t, "--accept-terms", "--ignore-dns"); err != nil || s.issued == "" {
		t.Fatalf("--ignore-dns: %v", err)
	}
	for _, code := range []string{
		certificate.CodePortBusy, certificate.CodePortClosed, certificate.CodeWrongAnswer, certificate.CodeRateLimited, certificate.CodeCAA,
		certificate.CodeNoAuthority, certificate.CodeRefused, certificate.CodeFailed, certificate.CodeNotManaged, certificate.CodeTermsChanged,
	} {
		s.answer = certificate.Result{Code: code, Detail: "what the authority said"}
		err := s.run(t, "--accept-terms", "--ignore-dns")
		wantCode(t, err, code)
		if !strings.Contains(err.Error(), "what the authority said") {
			t.Errorf("%s hides the cause: %v", code, err)
		}
	}
	srv := s.server(t)
	srv.Domain = srv.Host
	if err := s.app.store.UpdateServer(s.app.ctx, &srv); err != nil {
		t.Fatal(err)
	}
	if err := s.run(t); err == nil || !strings.Contains(err.Error(), "server set-domain main") {
		t.Errorf("without a domain: %v", err)
	}
}

func TestDeployAddsRenewalOnlyForManagedCertificates(t *testing.T) {
	clearRenderEnv(t)
	s := newCertificateServer(t)
	compose := func(profile string) string {
		t.Helper()
		srv := s.server(t)
		srv.PrimaryProfile, srv.EnabledProfiles = profile, profile
		bundle, _, err := s.app.renderDeployBundle(srv, "", "")
		if err != nil {
			t.Fatal(err)
		}
		defer deploy.CleanupBundle(bundle)
		raw, err := os.ReadFile(filepath.Join(bundle.Dir, "docker-compose.yml"))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	const service = "container_name: " + deploy.CertificateContainer
	ansible := compose(model.TransportProfileTLSSelfSNIWeb)
	if strings.Contains(ansible, service) {
		t.Error("a certificate from Ansible gets the renewal service")
	}
	s.manage(t, certificate.LetsEncrypt)
	managed := compose(model.TransportProfileTLSSelfSNIWeb)
	if strings.Count(managed, service) != 1 {
		t.Error("nothing renews the certificate")
	}
	if strings.Contains(managed, "/dev/null") || !strings.Contains(managed, ":/etc/xraykeeper-certs:ro") {
		t.Error("the alerts do not see the certificate")
	}
	if reality := compose(model.TransportProfileRealityTCPVision); strings.Contains(reality, service) || strings.Contains(reality, "xraykeeper-certs") {
		t.Error("a server without the TLS profile gets the service or the certificate")
	}
	s.put(t, testChain("example.com", -24*time.Hour, 60*24*time.Hour))
	if strings.Contains(compose(model.TransportProfileTLSSelfSNIWeb), service) {
		t.Error("the service runs for a certificate that another tool put there")
	}
	s.app.remoteExecHook = func(ssh.Config, time.Duration, string) (ssh.Result, error) {
		return ssh.Result{}, errors.New("connection lost")
	}
	srv := s.server(t)
	srv.PrimaryProfile, srv.EnabledProfiles = model.TransportProfileTLSSelfSNIWeb, model.TransportProfileTLSSelfSNIWeb
	if _, _, err := s.app.renderDeployBundle(srv, "", ""); err == nil {
		t.Error("a deploy that cannot tell must stop, or it would end the renewal")
	}
}

func TestJudgeCertificate(t *testing.T) {
	const day = 24 * time.Hour
	fresh, old := testChain("example.com", -10*day, 80*day), testChain("example.com", -75*day, 15*day)
	leaf := func(chain []byte) *x509.Certificate {
		cert, err := certificate.ParseLeaf(chain)
		if err != nil {
			t.Fatal(err)
		}
		return cert
	}
	ended, year := testChain("example.com", -91*day, -day), testChain("example.com", -300*day, 65*day)
	recent := testChain("example.com", -time.Hour, 89*day)
	managed := &certificate.Settings{Domain: "example.com", Leaf: leafHash(t, fresh)}
	managedAs := func(chain []byte) *certificate.Settings {
		return &certificate.Settings{Domain: "example.com", Leaf: leafHash(t, chain)}
	}
	failed := certificate.Status{Code: certificate.CodePortClosed, Detail: "timeout"}
	for name, tc := range map[string]struct {
		facts   certificateFacts
		status  doctor.Status
		message string
		hint    string
	}{
		"missing":       {certificateFacts{}, doctor.StatusFail, "no certificate", "server certificate main"},
		"damaged":       {certificateFacts{chain: []byte("x")}, doctor.StatusFail, "damaged", "--replace"},
		"other domain":  {certificateFacts{chain: testChain("other.example.com", -day, 89*day)}, doctor.StatusFail, "not for example.com", "--replace"},
		"ended":         {certificateFacts{chain: ended, settings: managedAs(ended), renewer: "running"}, doctor.StatusFail, "ended on", "server certificate main"},
		"Ansible":       {certificateFacts{chain: fresh}, doctor.StatusPass, "79 more days", ""},
		"Ansible, old":  {certificateFacts{chain: old}, doctor.StatusWarn, "ends in 14 days", "certbot renew --dry-run"},
		"managed":       {certificateFacts{chain: fresh, settings: managed, renewer: "running", served: leaf(fresh)}, doctor.StatusPass, "79 more days", ""},
		"managed, old":  {certificateFacts{chain: old, settings: managedAs(old), renewer: "running", status: failed}, doctor.StatusWarn, "the last renewal failed", "server certificate main"},
		"failed once":   {certificateFacts{chain: fresh, settings: managed, renewer: "running", status: failed}, doctor.StatusWarn, "tries again", "server certificate main"},
		"no service":    {certificateFacts{chain: fresh, settings: managed}, doctor.StatusWarn, "nothing renews", "deploy main"},
		"not reloaded":  {certificateFacts{chain: fresh, settings: managed, renewer: "running", served: leaf(old)}, doctor.StatusWarn, "older certificate", "restart main"},
		"just replaced": {certificateFacts{chain: recent, settings: managedAs(recent), renewer: "running", served: leaf(old)}, doctor.StatusPass, "", ""},
		"one year":      {certificateFacts{chain: year}, doctor.StatusPass, "64 more days", ""},
		"key":           {certificateFacts{chain: fresh, keyHash: "0", settings: managed, renewer: "running"}, doctor.StatusFail, "private key does not belong", "server certificate main"},
		"served ended":  {certificateFacts{chain: recent, settings: managedAs(recent), renewer: "running", served: leaf(ended)}, doctor.StatusFail, "Xray still shows", "restart main"},
		"served none":   {certificateFacts{chain: fresh, servesNone: true}, doctor.StatusFail, "Xray runs without one", "restart main"},
		"served other":  {certificateFacts{chain: fresh, served: leaf(testChain("old.example.com", -day, day))}, doctor.StatusFail, "Xray still shows", "restart main"},
		"overwritten":   {certificateFacts{chain: fresh, settings: managedAs(old)}, doctor.StatusPass, "79 more days", ""},
	} {
		t.Run(name, func(t *testing.T) {
			check := judgeCertificate(model.Server{Name: "main"}, "example.com", tc.facts, time.Now())
			if check.Status != tc.status || !strings.Contains(check.Message, tc.message) || !strings.Contains(check.Hint, tc.hint) {
				t.Errorf("got %+v", check)
			}
			if name == "overwritten" && !strings.Contains(strings.Join(check.Details, "\n"), "another program put its certificate") {
				t.Errorf("details %q do not say who renews it", check.Details)
			}
		})
	}
}
