// Package certificate gets the TLS certificate of a server from an ACME authority such as Let's
// Encrypt and renews it. It runs on the server: private keys are made there and never leave it.
package certificate

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"golang.org/x/crypto/acme"
)

// LetsEncrypt is the directory of the default authority.
const LetsEncrypt = acme.LetsEncryptURL

// Names inside the certificate directory. The first two are what Xray reads, and are the same
// files that the Ansible role writes.
const (
	ChainFile = "fullchain.pem"
	KeyFile   = "privkey.pem"

	// StateDir belongs to root alone: Xray sees the directory above, but cannot open this one.
	StateDir     = "renewal"
	SettingsFile = StateDir + "/settings.json"
	StatusFile   = StateDir + "/status.json"
	accountFile  = StateDir + "/account.key"

	// previousSuffix marks the copies of files that --replace put aside.
	previousSuffix = ".previous"
	// stagedPrefix starts the names of files that are not in their place yet.
	stagedPrefix = ".new-"
)

// Settings tell how the certificate is renewed. Their file exists only on servers whose
// certificate XrayKeeper manages.
type Settings struct {
	Domain    string `json:"domain"`
	Directory string `json:"directory"`
	// DirectoryCA holds PEM roots for an authority that public roots do not cover.
	DirectoryCA string `json:"directory_ca,omitempty"`
	// Terms is the address of the terms that the operator accepted.
	Terms      string    `json:"terms,omitempty"`
	AcceptedAt time.Time `json:"accepted_at,omitzero"`
	// Leaf is the fingerprint of the certificate that XrayKeeper got. Previous is the one before,
	// while the files are being replaced.
	Leaf     string `json:"leaf"`
	Previous string `json:"previous,omitempty"`
}

// Manages reports whether the chain on the server is the one that XrayKeeper got. Another tool may
// put its own certificate over it, and then has to renew it. A missing or damaged chain belongs to
// nobody, so it may be replaced.
func (s *Settings) Manages(chain []byte) bool {
	if s == nil {
		return false
	}
	leaf, err := ParseLeaf(chain)
	return err != nil || slices.Contains([]string{s.Leaf, s.Previous}, fingerprint(leaf))
}

func fingerprint(leaf *x509.Certificate) string {
	return fmt.Sprintf("%x", sha256.Sum256(leaf.Raw))
}

// KeyHash is the SHA-256 of the public key of a certificate, as
// `openssl pkey -pubout -outform DER | sha256sum` prints it for the private key.
func KeyHash(leaf *x509.Certificate) string {
	return fmt.Sprintf("%x", sha256.Sum256(leaf.RawSubjectPublicKeyInfo))
}

// Status is the result of the last automatic renewal. Code is empty after a success.
type Status struct {
	LastAttempt time.Time `json:"last_attempt,omitzero"`
	NextAttempt time.Time `json:"next_attempt,omitzero"`
	Code        string    `json:"code,omitempty"`
	Detail      string    `json:"detail,omitempty"`
}

// Result is what one attempt prints for the command line.
type Result struct {
	NotAfter time.Time `json:"not_after,omitzero"`
	Terms    string    `json:"terms,omitempty"`
	Code     string    `json:"code,omitempty"`
	Detail   string    `json:"detail,omitempty"`
}

// ParseLeaf reads the certificate of the server from a PEM chain.
func ParseLeaf(chain []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(chain)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("no PEM certificate found")
	}
	return x509.ParseCertificate(block.Bytes)
}

// RenewAt is when a renewal starts: with a third of the lifetime left, so 30 days before the end
// for 90 days, and early enough for the shorter lifetimes that authorities move to.
func RenewAt(leaf *x509.Certificate) time.Time {
	return leaf.NotAfter.Add(-leaf.NotAfter.Sub(leaf.NotBefore) / 3)
}

// maxWarning keeps a certificate that is valid for a year from a warning months before its end.
const maxWarning = 21 * 24 * time.Hour

// WarnAt is when a certificate should have been renewed long ago. It leaves automatic renewals,
// also those of certbot, about a week for further attempts.
func WarnAt(leaf *x509.Certificate) time.Time {
	return leaf.NotAfter.Add(-min(leaf.NotAfter.Sub(leaf.NotBefore)/4, maxWarning))
}

// Due reports whether the certificate must be replaced: the chain is damaged, for another domain or
// near its end, or the private key on the server is missing or belongs to another certificate.
func Due(chain []byte, keyFits bool, domain string, now time.Time) bool {
	leaf, err := ParseLeaf(chain)
	return err != nil || !keyFits || leaf.VerifyHostname(domain) != nil || !now.Before(RenewAt(leaf))
}

func readJSON(path string, value any) error {
	raw, err := os.ReadFile(path) // #nosec G304 -- a fixed name in the certificate directory.
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, value); err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	return nil
}

func (i *Issuer) writeJSON(name string, value any) error {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return i.write(name, append(raw, '\n'), 0o600)
}

// write replaces a file at once. Xray reads the certificate while it runs and gives up on a file
// that is missing, so there must be no moment without one.
func (i *Issuer) write(name string, data []byte, mode os.FileMode) error {
	tmp, err := i.stage(name, data, mode)
	if err != nil {
		return err
	}
	return errors.Join(i.move(tmp, name), removeIfThere(tmp))
}

// stage writes the new content of a file next to it, down to the disk.
func (i *Issuer) stage(name string, data []byte, mode os.FileMode) (string, error) {
	tmp, err := os.CreateTemp(filepath.Dir(i.path(name)), stagedPrefix+"*")
	if err != nil {
		return "", err
	}
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil {
		err = i.setGroup(tmp.Name())
	}
	if err == nil {
		err = tmp.Sync()
	}
	if err := errors.Join(err, tmp.Close()); err != nil {
		return "", errors.Join(err, os.Remove(tmp.Name()))
	}
	return tmp.Name(), nil
}

// move puts a staged file in its place.
func (i *Issuer) move(tmp, name string) error {
	if i.rename != nil {
		return i.rename(tmp, i.path(name))
	}
	return os.Rename(tmp, i.path(name))
}

func removeIfThere(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
