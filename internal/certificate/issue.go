package certificate

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/acme"
)

// issueTimeout covers the whole exchange with the authority.
const issueTimeout = 150 * time.Second

// Issuer works with the certificate directory of one server.
type Issuer struct {
	// Dir holds the certificate, its key and, in StateDir, what the renewal needs.
	Dir string
	// Listen is where the authority finds the answer to its question. It connects to port 80, so
	// another address is for tests. Nothing listens there outside an attempt.
	Listen string
	// GID is the group that may read the private key: the one that Xray runs as.
	GID int
	// Now replaces the clock in tests.
	Now func() time.Time

	rename  func(from, to string) error // replaces os.Rename in tests
	attempt Status                      // the last renewal, also when its status could not be saved
}

// Request says what to get.
type Request struct {
	Settings
	// AcceptTerms registers an account. It is set only after the operator agreed to the terms.
	AcceptTerms bool
	// Replace also puts a certificate aside that XrayKeeper did not get, and makes a new key.
	Replace bool
}

func (i *Issuer) now() time.Time {
	if i.Now != nil {
		return i.Now()
	}
	return time.Now()
}

func (i *Issuer) path(name string) string { return filepath.Join(i.Dir, name) }

// Settings returns the saved settings, or nil when XrayKeeper does not manage the certificate.
func (i *Issuer) Settings() (*Settings, error) {
	var settings Settings
	err := readJSON(i.path(SettingsFile), &settings)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &settings, nil
}

// Issue gets a certificate and installs it. Until the authority has signed the new certificate,
// the files of the old one stay as they are.
func (i *Issuer) Issue(ctx context.Context, request Request) (*x509.Certificate, error) {
	ctx, cancel := context.WithTimeout(ctx, issueTimeout)
	defer cancel()
	saved, err := i.Settings()
	if err != nil {
		return nil, fail(CodeFailed, "%v", err)
	}
	chain, err := i.readChain()
	if err != nil {
		return nil, fail(CodeFailed, "%v", err)
	}
	foreign := chain != nil && !saved.Manages(chain)
	if foreign && !request.Replace {
		return nil, fail(CodeNotManaged, "%s has a certificate that XrayKeeper did not get", i.Dir)
	}
	if err := i.prepareDirs(); err != nil {
		return nil, fail(CodeFailed, "prepare %s: %v", i.Dir, err)
	}
	// The port comes first: a busy one then costs no attempt at the authority. It also keeps two
	// attempts from running at the same time.
	answers, err := listen(i.Listen)
	if err != nil {
		return nil, err
	}
	defer answers.close()
	// A certificate that cannot be saved would still count against the limits of the authority.
	if err := i.checkWritable(); err != nil {
		return nil, fail(CodeFailed, "write to %s: %v", i.Dir, err)
	}

	account, err := i.loadKey(accountFile)
	if err != nil {
		if account, err = i.createKey(accountFile, 0o600); err != nil {
			return nil, fail(CodeFailed, "save the account key: %v", err)
		}
	}
	client, err := newClient(account, request.Settings)
	if err != nil {
		return nil, err
	}
	settings := request.Settings
	if request.AcceptTerms {
		directory, err := client.Discover(ctx)
		if err != nil {
			return nil, classify(err, false)
		}
		_, err = client.Register(ctx, &acme.Account{}, func(string) bool { return true })
		if err != nil && !errors.Is(err, acme.ErrAccountAlreadyExists) {
			return nil, termsChanged(classify(err, false), request)
		}
		settings.Terms, settings.AcceptedAt = directory.Terms, i.now().UTC().Truncate(time.Second)
	} else {
		// Without an account the client would go on and get an answer that explains nothing.
		if _, err := client.GetReg(ctx, ""); err != nil {
			return nil, classify(err, false)
		}
		if saved != nil {
			settings.Terms, settings.AcceptedAt = saved.Terms, saved.AcceptedAt
		}
	}

	// The same key at every renewal leaves one file to replace, so a certificate never stands next
	// to the key of another one.
	var key crypto.Signer
	if !request.Replace {
		key, _ = i.loadKey(KeyFile)
	}
	fresh := key == nil
	if fresh {
		if key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
			return nil, fail(CodeFailed, "%v", err)
		}
	}
	signed, leaf, err := order(ctx, client, answers, settings.Domain, key)
	if err != nil {
		return nil, termsChanged(err, request)
	}
	if foreign {
		if err := i.putAside(); err != nil {
			return nil, fail(CodeFailed, "keep the old certificate: %v", err)
		}
	}
	settings.Leaf = fingerprint(leaf)
	if old, err := ParseLeaf(chain); err == nil {
		settings.Previous = fingerprint(old)
	}
	if !fresh {
		key = nil
	}
	if err := i.install(settings, saved, key, signed); err != nil {
		return nil, fail(CodeFailed, "save the certificate: %v", err)
	}
	return leaf, nil
}

// termsChanged replaces the advice to accept the terms when that was just done: the authority wants
// the operator to do something on its own page.
func termsChanged(err error, request Request) error {
	var coded *Error
	if request.AcceptTerms && errors.As(err, &coded) && coded.ErrorCode == CodeTerms {
		coded.ErrorCode = CodeTermsChanged
	}
	return err
}

// readChain returns nil without a certificate.
func (i *Issuer) readChain() ([]byte, error) {
	chain, err := os.ReadFile(i.path(ChainFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return chain, err
}

// keyFits reports whether the private key on the server belongs to the certificate.
func (i *Issuer) keyFits(chain []byte) bool {
	key, err := i.loadKey(KeyFile)
	if err != nil {
		return false
	}
	leaf, err := ParseLeaf(chain)
	return err == nil && samePublicKey(leaf, key)
}

func samePublicKey(leaf *x509.Certificate, key crypto.Signer) bool {
	public, ok := leaf.PublicKey.(interface{ Equal(crypto.PublicKey) bool })
	return ok && public.Equal(key.Public())
}

func newClient(account crypto.Signer, settings Settings) (*acme.Client, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if settings.DirectoryCA != "" {
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM([]byte(settings.DirectoryCA)) {
			return nil, fail(CodeFailed, "the root certificate of the authority is not a PEM certificate")
		}
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
	}
	return &acme.Client{
		Key:          account,
		DirectoryURL: settings.Directory,
		UserAgent:    "xraykeeper",
		HTTPClient:   &http.Client{Transport: transport, Timeout: 30 * time.Second},
		RetryBackoff: func(n int, _ *http.Request, res *http.Response) time.Duration {
			// A rate limit lasts hours: report it instead of asking again.
			if n > 4 || res != nil && res.StatusCode == http.StatusTooManyRequests {
				return 0
			}
			return time.Duration(n) * time.Second
		},
	}, nil
}

// order proves with HTTP-01 that the domain leads here, and returns the signed chain as PEM.
func order(ctx context.Context, client *acme.Client, answers *answers, domain string, key crypto.Signer) ([]byte, *x509.Certificate, error) {
	order, err := client.AuthorizeOrder(ctx, acme.DomainIDs(domain))
	if err != nil {
		return nil, nil, classify(err, false)
	}
	for _, url := range order.AuthzURLs {
		authorization, err := client.GetAuthorization(ctx, url)
		if err != nil {
			return nil, nil, classify(err, false)
		}
		if authorization.Status == acme.StatusValid {
			continue
		}
		var challenge *acme.Challenge
		for _, offered := range authorization.Challenges {
			if offered.Type == "http-01" {
				challenge = offered
			}
		}
		if challenge == nil {
			return nil, nil, fail(CodeRefused, "the authority does not offer the check over port 80 (http-01)")
		}
		answer, err := client.HTTP01ChallengeResponse(challenge.Token)
		if err != nil {
			return nil, nil, fail(CodeFailed, "%v", err)
		}
		answers.set(client.HTTP01ChallengePath(challenge.Token), answer)
		if _, err := client.Accept(ctx, challenge); err != nil {
			return nil, nil, classify(err, false)
		}
		if _, err := client.WaitAuthorization(ctx, authorization.URI); err != nil {
			return nil, nil, classify(err, true)
		}
	}
	if order, err = client.WaitOrder(ctx, order.URI); err != nil {
		return nil, nil, classify(err, true)
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: []string{domain}}, key)
	if err != nil {
		return nil, nil, fail(CodeFailed, "%v", err)
	}
	der, _, err := client.CreateCertFromOrder(ctx, order, csr, true)
	if err != nil {
		return nil, nil, classify(err, true)
	}
	var chain []byte
	for _, one := range der {
		chain = append(chain, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: one})...)
	}
	leaf, err := ParseLeaf(chain)
	if err != nil {
		return nil, nil, fail(CodeRefused, "the authority sent no usable certificate: %v", err)
	}
	if err := leaf.VerifyHostname(domain); err != nil {
		return nil, nil, fail(CodeRefused, "the authority sent a certificate for another domain: %v", err)
	}
	if !samePublicKey(leaf, key) {
		return nil, nil, fail(CodeRefused, "the authority sent a certificate for another key")
	}
	return chain, leaf, nil
}

// putAside keeps copies of a certificate that XrayKeeper did not get.
func (i *Issuer) putAside() error {
	for name, mode := range map[string]os.FileMode{ChainFile: 0o644, KeyFile: 0o640} {
		old, err := os.ReadFile(i.path(name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := i.write(name+previousSuffix, old, mode); err != nil {
			return err
		}
	}
	return nil
}

// install puts a certificate, and a new key if there is one, in place. Both are on the disk before
// the first of them moves. The settings name the old and the new certificate until the end, so an
// interruption at any point leaves a certificate that the renewal knows and can repair.
func (i *Issuer) install(settings Settings, before *Settings, key crypto.Signer, chain []byte) error {
	stagedChain, err := i.stage(ChainFile, chain, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = removeIfThere(stagedChain) }()
	var stagedKey, oldKey string
	if key != nil {
		raw, err := encodeKey(key)
		if err != nil {
			return err
		}
		if stagedKey, err = i.stage(KeyFile, raw, 0o640); err != nil {
			return err
		}
		defer func() { _ = removeIfThere(stagedKey) }()
		// A second name of the old key: to put it back needs no space on the disk.
		oldKey = stagedKey + ".old"
		if err := os.Link(i.path(KeyFile), oldKey); errors.Is(err, os.ErrNotExist) {
			oldKey = ""
		} else if err != nil {
			return err
		} else {
			defer func() { _ = removeIfThere(oldKey) }()
		}
	}
	if err := i.writeJSON(SettingsFile, settings); err != nil {
		return err
	}
	restoreSettings := func() error {
		if before == nil {
			return removeIfThere(i.path(SettingsFile))
		}
		return i.writeJSON(SettingsFile, before)
	}
	if key != nil {
		if err := i.move(stagedKey, KeyFile); err != nil {
			return errors.Join(err, restoreSettings())
		}
	}
	if err := i.move(stagedChain, ChainFile); err != nil {
		if oldKey != "" {
			err = errors.Join(err, i.move(oldKey, KeyFile))
		}
		return errors.Join(err, restoreSettings())
	}
	settings.Previous = ""
	return errors.Join(
		i.writeJSON(SettingsFile, settings),
		i.writeJSON(StatusFile, Status{LastAttempt: i.now().UTC().Truncate(time.Second)}),
	)
}

// checkWritable tries what install will do, with a file as large as all of its files together. It
// also removes what an interrupted attempt left, which can be a private key. The port that this
// attempt holds shows that no other one is running.
func (i *Issuer) checkWritable() error {
	for _, dir := range []string{"", StateDir} {
		left, err := filepath.Glob(filepath.Join(i.path(dir), stagedPrefix+"*"))
		if err != nil {
			return err
		}
		for _, path := range left {
			if err := removeIfThere(path); err != nil {
				return err
			}
		}
		tmp, err := i.stage(filepath.Join(dir, "probe"), make([]byte, 64<<10), 0o600)
		if err != nil {
			return err
		}
		if err := os.Remove(tmp); err != nil {
			return err
		}
	}
	return nil
}

func (i *Issuer) prepareDirs() error {
	if err := os.MkdirAll(i.Dir, 0o750); err != nil { // #nosec G301 -- the group is the one of Xray.
		return err
	}
	if err := os.MkdirAll(i.path(StateDir), 0o700); err != nil {
		return err
	}
	// A strict umask must not lock Xray out.
	info, err := os.Stat(i.Dir)
	if err != nil {
		return err
	}
	if info.Mode().Perm() != 0o750 {
		if err := os.Chmod(i.Dir, 0o750); err != nil { // #nosec G302 -- as above.
			return err
		}
	}
	return i.setGroup(i.Dir)
}

// setGroup gives a file to the group of Xray. In the renewal service new files have it already,
// and the service may not change owners.
func (i *Issuer) setGroup(path string) error {
	if os.Getegid() == i.GID {
		return nil
	}
	return os.Chown(path, -1, i.GID)
}

func (i *Issuer) loadKey(name string) (crypto.Signer, error) {
	raw, err := os.ReadFile(i.path(name))
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, errors.New("no PEM key found")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	signer, ok := key.(crypto.Signer)
	if !ok {
		return nil, errors.New("unknown key type")
	}
	return signer, nil
}

func (i *Issuer) createKey(name string, mode os.FileMode) (crypto.Signer, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	raw, err := encodeKey(key)
	if err != nil {
		return nil, err
	}
	return key, i.write(name, raw, mode)
}

func encodeKey(key crypto.Signer) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// answers is the small web server that the authority asks. It knows nothing but the answers.
type answers struct {
	server *http.Server
	mu     sync.Mutex
	byPath map[string]string
}

func listen(address string) (*answers, error) {
	listener, err := net.Listen("tcp", address)
	if errors.Is(err, syscall.EADDRINUSE) {
		return nil, fail(CodePortBusy, "%s is in use", address)
	}
	if err != nil {
		return nil, fail(CodeFailed, "%v", err)
	}
	a := &answers{byPath: map[string]string{}}
	a.server = &http.Server{
		Handler: a, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, MaxHeaderBytes: 8192,
		ErrorLog: log.New(io.Discard, "", 0),
	}
	go func() { _ = a.server.Serve(listener) }()
	return a, nil
}

func (a *answers) set(path, answer string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.byPath[path] = answer
}

func (a *answers) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	answer, ok := a.byPath[r.URL.Path]
	a.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/plain")
	_, _ = io.WriteString(w, answer)
}

func (a *answers) close() { _ = a.server.Close() }
