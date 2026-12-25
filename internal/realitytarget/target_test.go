package realitytarget

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The certificate of httptest is valid for example.com and its subdomains.
const siteName = "example.com"

type site struct {
	name     string // asked name, siteName by default
	tls      *tls.Config
	http1    bool
	redirect string
	headers  map[string]string
}

func (s site) start(t *testing.T) (Target, *httptest.Server) {
	t.Helper()
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for key, value := range s.headers {
			w.Header().Set(key, value)
		}
		if s.redirect != "" {
			w.Header().Set("Location", s.redirect)
			w.WriteHeader(http.StatusFound)
		}
	}))
	server.EnableHTTP2 = !s.http1
	if s.tls != nil {
		server.TLS = s.tls.Clone()
	}
	server.StartTLS()
	t.Cleanup(server.Close)
	name := s.name
	if name == "" {
		name = siteName
	}
	return Target{Address: server.Listener.Addr().String(), ServerName: name}, server
}

type want struct {
	status      Status
	postQuantum string // yes, no or empty when unknown
	checks      map[string]Status
}

var sites = map[string]struct {
	site site
	want want
}{
	"good": {site{}, want{StatusOK, "yes", map[string]Status{
		CheckConnection: StatusOK, CheckTLS: StatusOK, CheckKeyExchange: StatusOK, CheckHTTP2: StatusOK, CheckCertificate: StatusOK, CheckRedirect: StatusOK, CheckCDN: StatusOK}}},
	"no post-quantum group":    {site{tls: &tls.Config{CurvePreferences: []tls.CurveID{tls.X25519}}}, want{StatusOK, "no", map[string]Status{CheckKeyExchange: StatusOK}}},
	"P-256 only":               {site{tls: &tls.Config{CurvePreferences: []tls.CurveID{tls.CurveP256}}}, want{StatusProblem, "no", map[string]Status{CheckTLS: StatusOK, CheckKeyExchange: StatusProblem}}},
	"TLS 1.2 only":             {site{tls: &tls.Config{MaxVersion: tls.VersionTLS12}}, want{StatusProblem, "no", map[string]Status{CheckTLS: StatusProblem, CheckKeyExchange: StatusNotChecked}}},
	"no HTTP/2":                {site{http1: true}, want{StatusWarning, "yes", map[string]Status{CheckHTTP2: StatusWarning, CheckRedirect: StatusOK}}},
	"wrong certificate":        {site{name: "other.test"}, want{StatusProblem, "yes", map[string]Status{CheckCertificate: StatusProblem, CheckTLS: StatusOK, CheckCDN: StatusNotChecked}}},
	"redirect to another site": {site{redirect: "https://elsewhere.test/"}, want{StatusWarning, "yes", map[string]Status{CheckRedirect: StatusWarning}}},
	"redirect to its own page": {site{redirect: "/en"}, want{StatusOK, "yes", map[string]Status{CheckRedirect: StatusOK}}},
	"open CDN":                 {site{headers: map[string]string{"Server": "cloudflare"}}, want{StatusWarning, "yes", map[string]Status{CheckCDN: StatusWarning}}},
	"closed CDN":               {site{headers: map[string]string{"Server": "AkamaiGHost", "X-Served-By": "cache-abc"}}, want{StatusOK, "yes", map[string]Status{CheckCDN: StatusOK}}},
}

func checkView(t *testing.T, view View, want want) {
	t.Helper()
	if view.Status != want.status {
		t.Errorf("status %s, want %s: %+v", view.Status, want.status, view.Checks)
	}
	got := ""
	if view.PostQuantum != nil {
		got = map[bool]string{true: "yes", false: "no"}[*view.PostQuantum]
	}
	if got != want.postQuantum {
		t.Errorf("post-quantum %q, want %q", got, want.postQuantum)
	}
	for name, status := range want.checks {
		if view.status(name) != status {
			t.Errorf("%s is %s, want %s: %+v", name, view.status(name), status, view.Checks)
		}
	}
}

func TestFromComputer(t *testing.T) {
	for name, tc := range sites {
		t.Run(name, func(t *testing.T) {
			target, server := tc.site.start(t)
			roots := x509.NewCertPool()
			roots.AddCert(server.Certificate())
			view := FromComputer(t.Context(), []Target{target}, Options{Roots: roots})[0]
			checkView(t, view, tc.want)
			if view.HandshakeMS == nil {
				t.Error("no handshake time")
			}
		})
	}
}

func TestFromComputerReportsUntrustedAndUnreachableSites(t *testing.T) {
	untrusted, _ := site{}.start(t)
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refused := closed.Addr().String()
	_ = closed.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	views := FromComputer(ctx, []Target{untrusted, {silent.Addr().String(), siteName}, {refused, siteName}}, Options{Roots: x509.NewCertPool()})
	for i, name := range []string{CheckCertificate, CheckTLS, CheckConnection} {
		if views[i].Status != StatusProblem || views[i].status(name) != StatusProblem {
			t.Errorf("%s: %+v", name, views[i])
		}
	}
	raw, _ := json.Marshal(views)
	if strings.Contains(string(raw), "127.0.0.1") {
		t.Errorf("a report must not contain addresses of this computer: %s", raw)
	}

	cancelled, stop := context.WithCancel(t.Context())
	stop()
	if view := FromComputer(cancelled, []Target{untrusted}, Options{})[0]; view.Status != StatusNotChecked {
		t.Errorf("a cancelled check: %+v", view)
	}
}

// The script runs for real here, against the same sites.
func TestServerScript(t *testing.T) {
	version, err := exec.Command("openssl", "version").Output()
	if err != nil || !strings.HasPrefix(string(version), "OpenSSL 3") && !strings.HasPrefix(string(version), "OpenSSL 4") {
		t.Skip("needs OpenSSL 3 or later")
	}
	kems, _ := exec.Command("openssl", "list", "-kem-algorithms").Output()
	postQuantum := strings.Contains(string(kems), "X25519MLKEM768")
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("needs curl")
	}
	var targets []Target
	var wants []want
	var names []string
	var ca string
	for name, tc := range sites {
		target, server := tc.site.start(t)
		names, targets, wants = append(names, name), append(targets, target), append(wants, tc.want)
		ca = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	}
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, []byte(ca), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSL_CERT_FILE", caFile)
	t.Setenv("CURL_CA_BUNDLE", caFile)
	output, err := exec.Command("sh", "-c", ServerScript(targets, true)).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	for i, view := range ParseServer(targets, string(output)) {
		t.Run(names[i], func(t *testing.T) {
			if !postQuantum {
				wants[i].postQuantum = ""
			}
			checkView(t, view, wants[i])
		})
	}
	// doctor leaves the front page out.
	output, _ = exec.Command("sh", "-c", ServerScript(targets[:1], false)).CombinedOutput()
	if view := ParseServer(targets[:1], string(output))[0]; view.status(CheckTLS) == StatusNotChecked || view.status(CheckRedirect) != StatusNotChecked {
		t.Errorf("without the front page: %+v", view)
	}
}

func TestParseServerNeverReportsOKWithoutEvidence(t *testing.T) {
	target := Target{siteName + ":443", siteName}
	good := "0|exit=0\n0|ca=1\n0|pq=0\n0|CONNECTED(00000003)\n0|Server Temp Key: X25519, 253 bits\n0|New, TLSv1.3, Cipher is TLS_AES_256_GCM_SHA384\n0|ALPN protocol: h2\n"
	for name, tc := range map[string]struct {
		output string
		status Status
		check  string
	}{
		"nothing":               {"", StatusNotChecked, CheckConnection},
		"another target":        {strings.ReplaceAll(good, "0|", "7|"), StatusNotChecked, CheckConnection},
		"no openssl":            {"0|openssl=missing\n", StatusNotChecked, CheckConnection},
		"old openssl":           {"0|exit=1\n0|ca=1\n0|pq=0\n", StatusNotChecked, CheckConnection},
		"no certificate result": {good, StatusNotChecked, CheckCertificate},
		"server without CAs":    {strings.Replace(good, "ca=1", "ca=0", 1) + "0|Verify return code: 20 (unable to get local issuer certificate)\n", StatusNotChecked, CheckCertificate},
		"untrusted":             {good + "0|Verify return code: 20 (unable to get local issuer certificate)\n", StatusProblem, CheckCertificate},
		"expired":               {good + "0|Verify return code: 10 (certificate has expired)\n", StatusProblem, CheckCertificate},
		"wrong name":            {good + "0|Verify return code: 62 (hostname mismatch)\n", StatusProblem, CheckCertificate},
		"good":                  {good + "0|Verify return code: 0 (ok)\n", StatusOK, CheckCertificate},
		"P-256":                 {strings.Replace(good, "X25519, 253", "ECDH, prime256v1, 256", 1) + "0|Verify return code: 0 (ok)\n", StatusProblem, CheckKeyExchange},
		"name not found":        {"0|exit=1\n0|ca=1\n0|80:error:10080002:BIO routines:BIO_lookup_ex:system lib\n0|connect:errno=0\n", StatusProblem, CheckConnection},
		"no answer":             {"0|exit=124\n0|ca=1\n", StatusProblem, CheckConnection},
		"no TLS answer":         {"0|exit=124\n0|ca=1\n0|CONNECTED(00000003)\n", StatusProblem, CheckTLS},
		"handshake failure":     {"0|exit=1\n0|ca=1\n0|CONNECTED(00000003)\n0|New, (NONE), Cipher is (NONE)\n0|Verify return code: 0 (ok)\n", StatusProblem, CheckTLS},
	} {
		t.Run(name, func(t *testing.T) {
			view := ParseServer([]Target{target}, tc.output)[0]
			if view.Status != tc.status || view.status(tc.check) != tc.status {
				t.Errorf("got %+v, want %s in %s", view, tc.status, tc.check)
			}
		})
	}
}

func TestServerScriptQuotesTheTarget(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "marker")
	target := Target{"127.0.0.1:1';touch${IFS}" + marker + ";'", "$(touch " + marker + ")"}
	_, _ = exec.Command("sh", "-c", ServerScript([]Target{target}, true)).CombinedOutput()
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the target was run as a command")
	}
}

func TestRankAndSuggest(t *testing.T) {
	view := func(status Status, ms int, cdn Status) View {
		v := View{Status: status, Checks: []Check{{CheckCDN, cdn, ""}}}
		if ms > 0 {
			v.HandshakeMS = &ms
		}
		return v
	}
	result := func(name string, computer, server View) Result {
		return NewResult(Target{name + ":443", name}, computer, server)
	}
	good := view(StatusOK, 5, StatusOK)
	ranked := Rank([]Result{
		result("blocked", view(StatusProblem, 0, StatusNotChecked), view(StatusOK, 1, StatusOK)),
		result("unknown", good, NotChecked("no openssl")),
		result("remark", good, view(StatusWarning, 1, StatusWarning)),
		result("untimed", good, view(StatusOK, 0, StatusNotChecked)),
		result("far", good, view(StatusOK, 90, StatusOK)),
		result("near", good, view(StatusOK, 9, StatusOK)),
		result("unseen", view(StatusOK, 5, StatusNotChecked), view(StatusOK, 2, StatusNotChecked)),
	})
	var order []string
	for _, r := range ranked {
		order = append(order, r.ServerName)
	}
	if got := strings.Join(order, " "); got != "unseen near far untimed remark unknown blocked" {
		t.Errorf("order: %s", got)
	}
	// The front page of the fastest one was not read, so nothing is known about its CDN.
	best, ok := Suggest(ranked)
	if !ok || best.ServerName != "near" || !strings.Contains(Reason(best), "9 ms") {
		t.Errorf("suggested %+v", best)
	}
	if _, ok := Suggest(ranked[4:]); ok {
		t.Error("a site that was not checked from both ends without a remark was suggested")
	}
}

func TestCandidatesAreComplete(t *testing.T) {
	seen := map[string]bool{}
	for _, candidate := range Candidates {
		host, port, err := net.SplitHostPort(candidate.Address)
		if err != nil || port != "443" || host != candidate.ServerName || seen[host] {
			t.Errorf("candidate %+v", candidate)
		}
		seen[host] = true
	}
}
