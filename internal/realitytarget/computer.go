package realitytarget

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/url"
	"sync"
	"syscall"
	"time"
)

const checkTimeout = 8 * time.Second

// Options are for tests; the zero value uses the network and the certificates of the system.
type Options struct {
	Dial  func(ctx context.Context, network, address string) (net.Conn, error)
	Roots *x509.CertPool
}

// FromComputer looks at the targets from this computer, a few at a time. It contacts nothing
// but the targets and uses no proxy.
func FromComputer(ctx context.Context, targets []Target, options Options) []View {
	views := make([]View, len(targets))
	slots := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, target := range targets {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			views[i] = evaluate(target, observe(ctx, target, options))
		})
	}
	wg.Wait()
	return views
}

func observe(ctx context.Context, target Target, options Options) facts {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	dial := options.Dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	raw, err := dial(ctx, "tcp", target.Address)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return facts{notChecked: "the check was cancelled"}
		}
		return facts{unreachable: dialProblem(err)}
	}
	defer func() { _ = raw.Close() }()

	var f facts
	conn := tls.Client(raw, &tls.Config{
		ServerName: target.ServerName,
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"h2", "http/1.1"},
		// Like a client app: keys for the first two, the others only by name.
		CurvePreferences: []tls.CurveID{tls.X25519MLKEM768, tls.X25519, tls.CurveP256, tls.CurveP384},
		// The certificate is verified below, so that a bad one does not hide the other results.
		InsecureSkipVerify: true, // #nosec G402 -- verified in VerifyConnection, nothing is sent after a failure.
		VerifyConnection: func(state tls.ConnectionState) error {
			f.certificate = certificateProblem(state, target.ServerName, options.Roots)
			return nil
		},
	})
	started := time.Now()
	if err := conn.HandshakeContext(ctx); err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return facts{notChecked: "the check was cancelled"}
		}
		return facts{handshake: handshakeProblem(err)}
	}
	elapsed := int(time.Since(started).Milliseconds())
	f.handshakeMS = &elapsed
	state := conn.ConnectionState()
	f.tls = tlsName(state.Version)
	f.group = groupName(state.CurveID)
	f.http2 = state.NegotiatedProtocol == "h2"
	if f.certificate == "" {
		f.http = readFrontPage(ctx, conn, target)
	}
	return f
}

// readFrontPage asks for the headers of the front page over the open connection.
func readFrontPage(ctx context.Context, conn *tls.Conn, target Target) *httpFacts {
	transport := &http.Transport{
		ForceAttemptHTTP2: true,
		DialTLSContext:    func(context.Context, string, string) (net.Conn, error) { return conn, nil },
	}
	defer transport.CloseIdleConnections()
	host := target.ServerName
	if _, port := hostPort(target.Address); port != "443" {
		host = net.JoinHostPort(host, port)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodHead, (&url.URL{Scheme: "https", Host: host, Path: "/"}).String(), nil)
	if err != nil {
		return nil
	}
	response, err := transport.RoundTrip(request)
	if err != nil {
		return nil
	}
	_ = response.Body.Close()
	out := &httpFacts{}
	out.cdn, out.open = cdnOf(response.Header.Get)
	if response.StatusCode >= 300 && response.StatusCode < 400 {
		if location, err := response.Location(); err == nil {
			out.redirect = location.Hostname()
		}
	}
	return out
}

func certificateProblem(state tls.ConnectionState, name string, roots *x509.CertPool) string {
	if len(state.PeerCertificates) == 0 {
		return "the site sent no certificate"
	}
	options := x509.VerifyOptions{DNSName: name, Roots: roots, Intermediates: x509.NewCertPool()}
	for _, certificate := range state.PeerCertificates[1:] {
		options.Intermediates.AddCert(certificate)
	}
	_, err := state.PeerCertificates[0].Verify(options)
	var wrongName x509.HostnameError
	var invalid x509.CertificateInvalidError
	switch {
	case err == nil:
		return ""
	case errors.As(err, &wrongName):
		return "the certificate is not valid for " + name
	case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		return "the certificate has expired or is not valid yet"
	}
	return "the certificate is not trusted"
}

// The error texts of the net package contain addresses of this computer, so they are not shown.
func dialProblem(err error) string {
	var dns *net.DNSError
	switch {
	case errors.As(err, &dns):
		return "the name cannot be resolved"
	case isTimeout(err):
		return "no answer in time"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "the connection was refused"
	}
	return "the site cannot be reached"
}

func handshakeProblem(err error) string {
	switch {
	case isTimeout(err):
		return "the TLS handshake got no answer; the name may be blocked on the way"
	case errors.Is(err, syscall.ECONNRESET):
		return "the connection was cut during the TLS handshake; the name may be blocked on the way"
	}
	return "the TLS handshake failed"
}

func isTimeout(err error) bool {
	var timeout net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout()
}

func tlsName(version uint16) string {
	if version == tls.VersionTLS13 {
		return "TLSv1.3"
	}
	return "TLSv1.2"
}

func groupName(id tls.CurveID) string {
	switch id {
	case 0:
		return ""
	case tls.CurveP256:
		return "P-256"
	case tls.CurveP384:
		return "P-384"
	}
	return id.String()
}
