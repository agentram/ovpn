package certificate

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testDomain = "vpn.example.test"

func freeAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().String()
}

func newIssuer(t *testing.T) (*Issuer, *authority) {
	t.Helper()
	address := freeAddress(t)
	issuer := &Issuer{Dir: filepath.Join(t.TempDir(), "certs"), Listen: address, GID: os.Getegid()}
	return issuer, newAuthority(t, address)
}

func code(err error) string {
	var coded *Error
	if errors.As(err, &coded) {
		return coded.Code()
	}
	return ""
}

func read(t *testing.T, issuer *Issuer, name string) string {
	t.Helper()
	raw, err := os.ReadFile(issuer.path(name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func mustIssue(t *testing.T, issuer *Issuer, request Request) *x509.Certificate {
	t.Helper()
	leaf, err := issuer.Issue(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	return leaf
}

func TestIssue(t *testing.T) {
	issuer, authority := newIssuer(t)
	leaf := mustIssue(t, issuer, Request{Settings: authority.settings(testDomain), AcceptTerms: true})
	if err := leaf.VerifyHostname(testDomain); err != nil {
		t.Fatal(err)
	}
	pair, err := tls.LoadX509KeyPair(issuer.path(ChainFile), issuer.path(KeyFile))
	if err != nil {
		t.Fatal("Xray could not load the files:", err)
	}
	if len(pair.Certificate) != 2 {
		t.Errorf("chain of %d certificates, want the one of the server and its issuer", len(pair.Certificate))
	}
	for name, mode := range map[string]os.FileMode{".": 0o750, ChainFile: 0o644, KeyFile: 0o640, StateDir: 0o700, SettingsFile: 0o600, accountFile: 0o600} {
		info, err := os.Stat(issuer.path(name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != mode {
			t.Errorf("%s has mode %o, want %o", name, info.Mode().Perm(), mode)
		}
	}
	settings, err := issuer.Settings()
	if err != nil || settings == nil {
		t.Fatal(settings, err)
	}
	if settings.Terms != authority.URL+"/terms-v1" || settings.AcceptedAt.IsZero() || settings.Domain != testDomain {
		t.Errorf("settings %+v do not say what was accepted", settings)
	}
	if connection, err := net.Dial("tcp", issuer.Listen); err == nil {
		connection.Close()
		t.Error("the port is still open after the attempt")
	}
	if left, _ := filepath.Glob(issuer.path("*/.new-*")); len(left) > 0 {
		t.Error("temporary files are left:", left)
	}
}

func TestIssueNeverAcceptsTermsByItself(t *testing.T) {
	issuer, authority := newIssuer(t)
	_, err := issuer.Issue(context.Background(), Request{Settings: authority.settings(testDomain)})
	if code(err) != CodeTerms {
		t.Fatalf("got %v", err)
	}
	if accounts, orders, _ := authority.counts(); accounts != 0 || orders != 0 {
		t.Errorf("registered %d accounts and made %d orders", accounts, orders)
	}
	if settings, _ := issuer.Settings(); settings != nil {
		t.Error("a failed first attempt must not look like a managed certificate")
	}
}

func TestIssueKeepsCertificateOfOthers(t *testing.T) {
	issuer, authority := newIssuer(t)
	if err := os.MkdirAll(issuer.Dir, 0o750); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{ChainFile, KeyFile} {
		if err := os.WriteFile(issuer.path(name), []byte("from Ansible: "+name), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	request := Request{Settings: authority.settings(testDomain), AcceptTerms: true}
	if _, err := issuer.Issue(context.Background(), request); code(err) != CodeNotManaged {
		t.Fatalf("got %v", err)
	}
	issuer.renewOnce(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if read(t, issuer, ChainFile) != "from Ansible: "+ChainFile || read(t, issuer, KeyFile) != "from Ansible: "+KeyFile {
		t.Fatal("the certificate of another tool changed")
	}
	if accounts, _, _ := authority.counts(); accounts != 0 {
		t.Error("contacted the authority")
	}

	// A failed takeover changes nothing either.
	request.Replace, authority.problem = true, "connection"
	if _, err := issuer.Issue(context.Background(), request); code(err) != CodePortClosed {
		t.Fatalf("got %v", err)
	}
	if read(t, issuer, ChainFile) != "from Ansible: "+ChainFile {
		t.Fatal("a failed attempt changed the certificate")
	}
	authority.problem = ""
	mustIssue(t, issuer, request)
	if read(t, issuer, ChainFile+previousSuffix) != "from Ansible: "+ChainFile || read(t, issuer, KeyFile+previousSuffix) != "from Ansible: "+KeyFile {
		t.Error("the replaced certificate is not kept")
	}
}

func TestIssueFailures(t *testing.T) {
	for problem, want := range map[string]string{
		"connection": CodePortClosed, "dns": CodeDNS, "unauthorized": CodeWrongAnswer, "caa": CodeCAA, "rejectedIdentifier": CodeRefused,
	} {
		t.Run(problem, func(t *testing.T) {
			issuer, authority := newIssuer(t)
			authority.problem = problem
			_, err := issuer.Issue(context.Background(), Request{Settings: authority.settings(testDomain), AcceptTerms: true})
			if code(err) != want {
				t.Fatalf("got %s (%v), want %s", code(err), err, want)
			}
			if !strings.Contains(err.Error(), "192.0.2.10: check failed") || strings.Contains(err.Error(), "\x1b") {
				t.Errorf("the answer of the authority is missing or not cleaned: %q", err)
			}
		})
	}
	t.Run("busy port", func(t *testing.T) {
		issuer, authority := newIssuer(t)
		listener, err := net.Listen("tcp", issuer.Listen)
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		_, err = issuer.Issue(context.Background(), Request{Settings: authority.settings(testDomain), AcceptTerms: true})
		if code(err) != CodePortBusy {
			t.Fatalf("got %v", err)
		}
		if accounts, _, _ := authority.counts(); accounts != 0 {
			t.Error("a busy port must not cost an attempt at the authority")
		}
	})
	t.Run("rate limit", func(t *testing.T) {
		issuer, authority := newIssuer(t)
		authority.limited = true
		_, err := issuer.Issue(context.Background(), Request{Settings: authority.settings(testDomain), AcceptTerms: true})
		var coded *Error
		if !errors.As(err, &coded) || coded.ErrorCode != CodeRateLimited || coded.RetryAfter < 23*time.Hour {
			t.Fatalf("got %+v", err)
		}
	})
	t.Run("no authority", func(t *testing.T) {
		issuer, authority := newIssuer(t)
		settings := authority.settings(testDomain)
		authority.Close()
		if _, err := issuer.Issue(context.Background(), Request{Settings: settings, AcceptTerms: true}); code(err) != CodeNoAuthority {
			t.Fatalf("got %v", err)
		}
	})
}

func TestRenew(t *testing.T) {
	issuer, authority := newIssuer(t)
	clock := time.Now()
	issuer.Now = func() time.Time { return clock }
	authority.now = issuer.Now
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()
	mustIssue(t, issuer, Request{Settings: authority.settings(testDomain), AcceptTerms: true})
	chain, key := read(t, issuer, ChainFile), read(t, issuer, KeyFile)

	clock = clock.Add(59 * 24 * time.Hour)
	issuer.renewOnce(ctx, logger)
	if _, orders, _ := authority.counts(); orders != 1 || read(t, issuer, ChainFile) != chain {
		t.Fatal("renewed too early")
	}

	// A failure keeps the certificate, is saved for doctor, and is not repeated every hour.
	clock = clock.Add(2 * 24 * time.Hour)
	authority.problem = "connection"
	issuer.renewOnce(ctx, logger)
	var status Status
	if err := readJSON(issuer.path(StatusFile), &status); err != nil || status.Code != CodePortClosed || status.Detail == "" {
		t.Fatalf("status %+v, %v", status, err)
	}
	if read(t, issuer, ChainFile) != chain {
		t.Fatal("a failed renewal changed the certificate")
	}
	authority.problem = ""
	clock = clock.Add(time.Hour)
	issuer.renewOnce(ctx, logger)
	if _, orders, _ := authority.counts(); orders != 2 {
		t.Fatalf("%d orders: asked again too soon", orders)
	}

	clock = clock.Add(6 * time.Hour)
	issuer.renewOnce(ctx, logger)
	renewed := read(t, issuer, ChainFile)
	if renewed == chain {
		t.Fatal("not renewed")
	}
	if read(t, issuer, KeyFile) != key {
		t.Error("the key changed: Xray could read a certificate that does not fit")
	}
	if _, err := tls.LoadX509KeyPair(issuer.path(ChainFile), issuer.path(KeyFile)); err != nil {
		t.Error(err)
	}
	status = Status{}
	if err := readJSON(issuer.path(StatusFile), &status); err != nil || status.Code != "" {
		t.Errorf("the old failure is still there: %+v, %v", status, err)
	}
	settings, _ := issuer.Settings()
	if settings.Terms == "" || settings.AcceptedAt.IsZero() {
		t.Error("the renewal lost what the operator accepted")
	}
	if accounts, _, _ := authority.counts(); accounts != 1 {
		t.Errorf("%d accounts, want the one of the first certificate", accounts)
	}

	// --replace is the way out of a leaked key.
	mustIssue(t, issuer, Request{Settings: authority.settings(testDomain), Replace: true})
	if read(t, issuer, KeyFile) == key {
		t.Error("--replace kept the key")
	}
}

func TestRenewAfterAnInterruptedInstallation(t *testing.T) {
	issuer, authority := newIssuer(t)
	mustIssue(t, issuer, Request{Settings: authority.settings(testDomain), AcceptTerms: true})
	if err := os.Remove(issuer.path(ChainFile)); err != nil {
		t.Fatal(err)
	}
	issuer.renewOnce(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, err := tls.LoadX509KeyPair(issuer.path(ChainFile), issuer.path(KeyFile)); err != nil {
		t.Fatal(err)
	}
}

func TestAnswersOnlyTheQuestion(t *testing.T) {
	address := freeAddress(t)
	answers, err := listen(address)
	if err != nil {
		t.Fatal(err)
	}
	defer answers.close()
	answers.set("/.well-known/acme-challenge/abc", "abc.print")
	for path, want := range map[string]int{"/.well-known/acme-challenge/abc": 200, "/.well-known/acme-challenge/": 404, "/": 404} {
		response, err := http.Get("http://" + address + path)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != want {
			t.Errorf("%s: %d, want %d", path, response.StatusCode, want)
		}
	}
}

func TestTimesFollowTheLifetime(t *testing.T) {
	start := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for days, want := range map[int][2]int{365: {243, 344}, 90: {60, 69}, 45: {30, 33}, 6: {4, 4}} {
		leaf := &x509.Certificate{NotBefore: start, NotAfter: start.AddDate(0, 0, days)}
		renew, warn := RenewAt(leaf), WarnAt(leaf)
		if int(renew.Sub(start).Hours()/24) != want[0] || int(warn.Sub(start).Hours()/24) != want[1] || !warn.After(renew) {
			t.Errorf("%d days: renewed after %s, warned after %s", days, renew.Sub(start), warn.Sub(start))
		}
	}
}

func TestInterruptedReplacementIsRepaired(t *testing.T) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, stop := range []string{KeyFile, ChainFile} {
		t.Run("before "+stop, func(t *testing.T) {
			issuer, authority := newIssuer(t)
			mustIssue(t, issuer, Request{Settings: authority.settings(testDomain), AcceptTerms: true})
			// The process ends right before one of the files moves: nothing after that happens.
			copyOf := t.TempDir()
			issuer.rename = func(from, to string) error {
				if filepath.Base(to) == stop {
					if err := os.CopyFS(filepath.Join(copyOf, "certs"), os.DirFS(issuer.Dir)); err != nil {
						t.Fatal(err)
					}
				}
				return os.Rename(from, to)
			}
			mustIssue(t, issuer, Request{Settings: authority.settings(testDomain), Replace: true})

			after := &Issuer{Dir: filepath.Join(copyOf, "certs"), Listen: issuer.Listen, GID: issuer.GID}
			settings, err := after.Settings()
			if err != nil || !settings.Manages([]byte(read(t, after, ChainFile))) {
				t.Fatal("the renewal takes the certificate for one of another tool:", err)
			}
			after.renewOnce(context.Background(), quiet)
			if _, err := tls.LoadX509KeyPair(after.path(ChainFile), after.path(KeyFile)); err != nil {
				t.Error("not repaired:", err)
			}
			if left, _ := filepath.Glob(after.path(stagedPrefix + "*")); stop == ChainFile && len(left) > 0 {
				t.Error("files of the interrupted attempt are left:", left)
			}
		})
	}
}

func TestFailedReplacementPutsTheKeyBack(t *testing.T) {
	issuer, authority := newIssuer(t)
	mustIssue(t, issuer, Request{Settings: authority.settings(testDomain), AcceptTerms: true})
	settings := read(t, issuer, SettingsFile)
	issuer.rename = func(from, to string) error {
		if filepath.Base(to) == ChainFile {
			return errors.New("disk error")
		}
		return os.Rename(from, to)
	}
	if _, err := issuer.Issue(context.Background(), Request{Settings: authority.settings(testDomain), Replace: true}); code(err) != CodeFailed {
		t.Fatalf("got %v", err)
	}
	if _, err := tls.LoadX509KeyPair(issuer.path(ChainFile), issuer.path(KeyFile)); err != nil {
		t.Error("the old certificate does not work any more:", err)
	}
	if read(t, issuer, SettingsFile) != settings {
		t.Error("the settings are not the old ones")
	}
	if left, _ := filepath.Glob(issuer.path(stagedPrefix + "*")); len(left) > 0 {
		t.Error("temporary files are left:", left)
	}
}

func TestRenewWithoutAFittingKey(t *testing.T) {
	for name, key := range map[string]string{"missing": "", "damaged": "x"} {
		t.Run(name, func(t *testing.T) {
			issuer, authority := newIssuer(t)
			mustIssue(t, issuer, Request{Settings: authority.settings(testDomain), AcceptTerms: true})
			if err := os.Remove(issuer.path(KeyFile)); err != nil {
				t.Fatal(err)
			}
			if key != "" {
				if err := os.WriteFile(issuer.path(KeyFile), []byte(key), 0o640); err != nil {
					t.Fatal(err)
				}
			}
			issuer.renewOnce(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)))
			if _, err := tls.LoadX509KeyPair(issuer.path(ChainFile), issuer.path(KeyFile)); err != nil {
				t.Error("not repaired:", err)
			}
		})
	}
}

func TestCertificateOfAnotherToolOverOurs(t *testing.T) {
	issuer, authority := newIssuer(t)
	other, _ := newIssuer(t)
	other.Listen = issuer.Listen
	mustIssue(t, issuer, Request{Settings: authority.settings(testDomain), AcceptTerms: true})
	mustIssue(t, other, Request{Settings: authority.settings(testDomain), AcceptTerms: true})
	for _, name := range []string{ChainFile, KeyFile} {
		if err := os.WriteFile(issuer.path(name), []byte(read(t, other, name)), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	theirs := read(t, issuer, ChainFile)
	issuer.Now = func() time.Time { return time.Now().Add(80 * 24 * time.Hour) }
	issuer.renewOnce(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if read(t, issuer, ChainFile) != theirs {
		t.Fatal("the renewal replaced the certificate of another tool")
	}
	if _, err := issuer.Issue(context.Background(), Request{Settings: authority.settings(testDomain)}); code(err) != CodeNotManaged {
		t.Fatalf("got %v", err)
	}
	mustIssue(t, issuer, Request{Settings: authority.settings(testDomain), Replace: true})
	if read(t, issuer, ChainFile+previousSuffix) != theirs {
		t.Error("the replaced certificate is not kept")
	}
	if settings, _ := issuer.Settings(); settings.Terms == "" || !settings.Manages([]byte(read(t, issuer, ChainFile))) || settings.Manages([]byte(theirs)) {
		t.Errorf("settings after the takeover: %+v", settings)
	}
}

func TestFullDiskCostsNoOrder(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes everywhere")
	}
	issuer, authority := newIssuer(t)
	mustIssue(t, issuer, Request{Settings: authority.settings(testDomain), AcceptTerms: true})
	if err := os.Chmod(issuer.path(StateDir), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(issuer.path(StateDir), 0o700) })
	clock := time.Now().Add(70 * 24 * time.Hour)
	issuer.Now = func() time.Time { return clock }
	if _, err := issuer.Issue(context.Background(), Request{Settings: authority.settings(testDomain)}); code(err) != CodeFailed {
		t.Fatalf("got %v", err)
	}
	if _, orders, _ := authority.counts(); orders != 1 {
		t.Errorf("%d orders for a certificate that cannot be saved", orders)
	}
}

func TestNextAttemptSurvivesALostStatus(t *testing.T) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	issuer, authority := newIssuer(t)
	mustIssue(t, issuer, Request{Settings: authority.settings(testDomain), AcceptTerms: true})
	clock := time.Now().Add(70 * 24 * time.Hour)
	issuer.Now = func() time.Time { return clock }
	authority.problem = "connection"
	issuer.renewOnce(context.Background(), quiet)
	if err := os.Remove(issuer.path(StatusFile)); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Hour)
	issuer.renewOnce(context.Background(), quiet)
	if _, orders, _ := authority.counts(); orders != 2 {
		t.Errorf("%d orders: asked again after an hour", orders)
	}
}

func TestStatusWaits(t *testing.T) {
	now := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		last, next time.Duration
		want       bool
	}{
		"too early":           {-time.Hour, 5 * time.Hour, true},
		"time for it":         {-7 * time.Hour, -time.Hour, false},
		"last in the future":  {24 * time.Hour, 30 * time.Hour, false},
		"asked to wait weeks": {-49 * time.Hour, 400 * time.Hour, false},
	} {
		if got := (Status{LastAttempt: now.Add(tc.last), NextAttempt: now.Add(tc.next)}).waits(now); got != tc.want {
			t.Errorf("%s: %t", name, got)
		}
	}
}

func TestChangedTermsNameThePageOfTheAuthority(t *testing.T) {
	issuer, authority := newIssuer(t)
	mustIssue(t, issuer, Request{Settings: authority.settings(testDomain), AcceptTerms: true})
	authority.newTerms = true
	for accept, want := range map[bool]string{false: CodeTerms, true: CodeTermsChanged} {
		_, err := issuer.Issue(context.Background(), Request{Settings: authority.settings(testDomain), AcceptTerms: accept})
		if code(err) != want || !strings.Contains(err.Error(), authority.URL+"/terms-v2") {
			t.Errorf("accept=%t: %s, %v", accept, code(err), err)
		}
	}
}
