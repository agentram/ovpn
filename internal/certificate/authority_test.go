package certificate

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/acme"
)

// authority is a small ACME server (RFC 8555). It checks signatures, nonces and the HTTP-01 answer
// like a real one, and connects to the server under test at target instead of port 80.
type authority struct {
	*httptest.Server
	target   string
	lifetime time.Duration
	now      func() time.Time
	// problem is the answer to the next check of a domain, as an ACME problem type.
	problem string
	// limited makes new orders hit a rate limit.
	limited bool
	// newTerms makes new orders wait for the operator to visit a page of the authority.
	newTerms bool

	mu       sync.Mutex
	key      *ecdsa.PrivateKey
	root     *x509.Certificate
	nonces   map[string]bool
	accounts map[string]*ecdsa.PublicKey // by URL
	status   map[string]string           // authorizations by domain
	issued   map[string][]byte           // chains by domain
	orders   int
	checks   int
}

func newAuthority(t *testing.T, target string) *authority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test authority"}, IsCA: true, BasicConstraintsValid: true,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(365 * 24 * time.Hour), KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	root, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	a := &authority{
		target: target, lifetime: 90 * 24 * time.Hour, now: time.Now, key: key, root: root, nonces: map[string]bool{},
		accounts: map[string]*ecdsa.PublicKey{}, status: map[string]string{}, issued: map[string][]byte{},
	}
	a.Server = httptest.NewTLSServer(a)
	t.Cleanup(a.Close)
	return a
}

func (a *authority) settings(domain string) Settings {
	return Settings{
		Domain: domain, Directory: a.URL + "/directory",
		DirectoryCA: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: a.Certificate().Raw})),
	}
}

func (a *authority) counts() (accounts, orders, checks int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.accounts), a.orders, a.checks
}

func reply(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func refuse(w http.ResponseWriter, status int, kind, detail string) {
	reply(w, status, map[string]any{"type": problemNamespace + kind, "detail": detail, "status": status})
}

func (a *authority) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	nonce := rand.Text()
	a.nonces[nonce] = true
	w.Header().Set("Replay-Nonce", nonce)
	if r.URL.Path == "/directory" {
		reply(w, http.StatusOK, map[string]any{
			"newNonce": a.URL + "/nonce", "newAccount": a.URL + "/account", "newOrder": a.URL + "/order",
			"revokeCert": a.URL + "/revoke", "keyChange": a.URL + "/key",
			"meta": map[string]any{"termsOfService": a.URL + "/terms-v1"},
		})
		return
	}
	if r.URL.Path == "/nonce" {
		return
	}
	payload, public, problem := a.verify(r)
	if problem != "" {
		refuse(w, http.StatusBadRequest, problem, "bad request")
		return
	}
	step, domain, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	switch step {
	case "account":
		a.newAccount(w, payload, public)
	case "order":
		if domain == "" {
			var order struct{ Identifiers []struct{ Value string } }
			_ = json.Unmarshal(payload, &order)
			if a.limited {
				w.Header().Set("Retry-After", "86400")
				refuse(w, http.StatusTooManyRequests, "rateLimited", "too many certificates already issued")
				return
			}
			if a.newTerms {
				w.Header().Set("Link", "<"+a.URL+"/terms-v2>;rel=\"terms-of-service\"")
				refuse(w, http.StatusForbidden, "userActionRequired", "the terms have changed")
				return
			}
			domain = order.Identifiers[0].Value
			a.orders++
			a.status[domain] = "pending"
			delete(a.issued, domain)
			w.Header().Set("Location", a.URL+"/order/"+domain)
			a.order(w, http.StatusCreated, domain)
			return
		}
		a.order(w, http.StatusOK, domain)
	case "authorization":
		a.authorization(w, domain)
	case "challenge":
		a.check(domain, public)
		reply(w, http.StatusOK, a.challenge(domain))
	case "finalize":
		a.finalize(w, domain, payload)
	case "certificate":
		w.Header().Set("Content-Type", "application/pem-certificate-chain")
		_, _ = w.Write(a.issued[domain])
	default:
		http.NotFound(w, r)
	}
}

// verify opens a signed request and returns its payload and the key of the account.
func (a *authority) verify(r *http.Request) ([]byte, *ecdsa.PublicKey, string) {
	decode := base64.RawURLEncoding.DecodeString
	var body struct{ Protected, Payload, Signature string }
	raw, _ := io.ReadAll(r.Body)
	if json.Unmarshal(raw, &body) != nil {
		return nil, nil, "malformed"
	}
	var header struct {
		Nonce, URL, KID string
		JWK             *struct{ X, Y string }
	}
	protected, _ := decode(body.Protected)
	if json.Unmarshal(protected, &header) != nil || header.URL != a.URL+r.URL.Path {
		return nil, nil, "malformed"
	}
	if !a.nonces[header.Nonce] {
		return nil, nil, "badNonce"
	}
	delete(a.nonces, header.Nonce)
	public := a.accounts[header.KID]
	if header.JWK != nil {
		// Only a new account may show its key instead of its name.
		if r.URL.Path != "/account" {
			return nil, nil, "malformed"
		}
		x, _ := decode(header.JWK.X)
		y, _ := decode(header.JWK.Y)
		var err error
		if public, err = ecdsa.ParseUncompressedPublicKey(elliptic.P256(), append(append([]byte{4}, x...), y...)); err != nil {
			return nil, nil, "badPublicKey"
		}
	}
	if public == nil {
		return nil, nil, "accountDoesNotExist"
	}
	signature, _ := decode(body.Signature)
	sum := sha256.Sum256([]byte(body.Protected + "." + body.Payload))
	if len(signature) != 64 || !ecdsa.Verify(public, sum[:], new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])) {
		return nil, nil, "malformed"
	}
	payload, _ := decode(body.Payload)
	return payload, public, ""
}

func (a *authority) newAccount(w http.ResponseWriter, payload []byte, public *ecdsa.PublicKey) {
	var request struct {
		TermsOfServiceAgreed, OnlyReturnExisting bool
	}
	_ = json.Unmarshal(payload, &request)
	thumbprint, _ := acme.JWKThumbprint(public)
	url := a.URL + "/account/" + thumbprint
	status := http.StatusOK
	if a.accounts[url] == nil {
		switch {
		case request.OnlyReturnExisting:
			refuse(w, http.StatusBadRequest, "accountDoesNotExist", "no such account")
			return
		case !request.TermsOfServiceAgreed:
			refuse(w, http.StatusForbidden, "userActionRequired", "the terms are not accepted")
			return
		}
		a.accounts[url], status = public, http.StatusCreated
	}
	w.Header().Set("Location", url)
	reply(w, status, map[string]any{"status": "valid"})
}

func (a *authority) order(w http.ResponseWriter, code int, domain string) {
	status := map[string]string{"pending": "pending", "valid": "ready", "invalid": "invalid"}[a.status[domain]]
	order := map[string]any{
		"identifiers":    []any{map[string]string{"type": "dns", "value": domain}},
		"authorizations": []string{a.URL + "/authorization/" + domain},
		"finalize":       a.URL + "/finalize/" + domain,
	}
	if a.issued[domain] != nil {
		status = "valid"
		order["certificate"] = a.URL + "/certificate/" + domain
	}
	order["status"] = status
	reply(w, code, order)
}

func token(domain string) string { return "token-" + strings.ReplaceAll(domain, ".", "-") }

func (a *authority) challenge(domain string) map[string]any {
	challenge := map[string]any{"type": "http-01", "url": a.URL + "/challenge/" + domain, "token": token(domain), "status": a.status[domain]}
	if a.status[domain] == "invalid" {
		challenge["error"] = map[string]any{"type": problemNamespace + a.problem, "detail": "192.0.2.10: check failed\x1b[31m", "status": 400}
	}
	return challenge
}

func (a *authority) authorization(w http.ResponseWriter, domain string) {
	reply(w, http.StatusOK, map[string]any{
		"status": a.status[domain], "identifier": map[string]string{"type": "dns", "value": domain},
		"challenges": []any{map[string]any{"type": "dns-01", "url": a.URL + "/none", "token": "unused", "status": "pending"}, a.challenge(domain)},
	})
}

func (a *authority) check(domain string, account crypto.PublicKey) {
	a.checks++
	if a.problem != "" {
		a.status[domain] = "invalid"
		return
	}
	a.status[domain] = "invalid"
	a.problem = "unauthorized"
	response, err := http.Get("http://" + a.target + "/.well-known/acme-challenge/" + token(domain))
	if err != nil {
		a.problem = "connection"
		return
	}
	defer response.Body.Close()
	got, _ := io.ReadAll(response.Body)
	thumbprint, _ := acme.JWKThumbprint(account)
	if string(got) == token(domain)+"."+thumbprint {
		a.status[domain], a.problem = "valid", ""
	}
}

func (a *authority) finalize(w http.ResponseWriter, domain string, payload []byte) {
	var request struct{ CSR string }
	_ = json.Unmarshal(payload, &request)
	der, _ := base64.RawURLEncoding.DecodeString(request.CSR)
	csr, err := x509.ParseCertificateRequest(der)
	if err != nil || csr.CheckSignature() != nil || len(csr.DNSNames) != 1 || csr.DNSNames[0] != domain || a.status[domain] != "valid" {
		refuse(w, http.StatusForbidden, "badCSR", "bad request for a certificate")
		return
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(int64(a.orders + 1)), DNSNames: csr.DNSNames,
		NotBefore: a.now().Add(-time.Hour), NotAfter: a.now().Add(-time.Hour).Add(a.lifetime),
	}
	leaf, err := x509.CreateCertificate(rand.Reader, template, a.root, csr.PublicKey, a.key)
	if err != nil {
		refuse(w, http.StatusInternalServerError, "serverInternal", err.Error())
		return
	}
	for _, one := range [][]byte{leaf, a.root.Raw} {
		a.issued[domain] = append(a.issued[domain], pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: one})...)
	}
	// Authorities sign after this answer, and not all of them repeat the address of the order here.
	reply(w, http.StatusOK, map[string]any{"status": "processing"})
}
