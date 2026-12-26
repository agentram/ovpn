package main

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	// The small container image has no list of public authorities.
	_ "golang.org/x/crypto/x509roots/fallback"

	"xraykeeper/internal/certificate"
	"xraykeeper/internal/deploy/site"
	"xraykeeper/internal/logx"
)

// xrayGID is the group of the Xray image, which reads the private key.
const xrayGID = 65532

// runCertificate gets the certificate of the server once (issue) or keeps it valid (renew).
func runCertificate(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("use issue or renew")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	var request certificate.Request
	var directoryCA, siteDir string
	issuer := &certificate.Issuer{}
	fs := flag.NewFlagSet("certificate "+args[0], flag.ContinueOnError)
	fs.StringVar(&issuer.Dir, "dir", "/opt/xraykeeper/certs", "certificate directory")
	fs.StringVar(&issuer.Listen, "listen", ":80", "address where the authority checks the domain")
	fs.IntVar(&issuer.GID, "gid", xrayGID, "group that reads the private key")
	switch args[0] {
	case "renew":
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		level, _ := logx.ParseLevel("info")
		issuer.Renew(ctx, logx.NewTextLogger(level).With("component", "xraykeeper-certificate"))
		return nil
	case "issue":
		fs.StringVar(&request.Domain, "domain", "", "domain of the server")
		fs.StringVar(&request.Directory, "directory", certificate.LetsEncrypt, "ACME directory of the authority")
		fs.StringVar(&directoryCA, "directory-ca", "", "root certificates of the authority, PEM in Base64")
		fs.StringVar(&siteDir, "site-dir", "", "directory of the web page; a page is written if it has none")
		fs.BoolVar(&request.AcceptTerms, "accept-terms", false, "the operator agreed to the terms of the authority")
		fs.BoolVar(&request.Replace, "replace", false, "replace any certificate that is there")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown command %q; use issue or renew", args[0])
	}
	if request.Domain == "" {
		return errors.New("--domain is required")
	}
	roots, err := base64.StdEncoding.DecodeString(directoryCA)
	if err != nil {
		return errors.New("--directory-ca is not Base64")
	}
	request.DirectoryCA = string(roots)

	// The caller reads the result from the output: an exit status cannot carry a code.
	var result certificate.Result
	var leaf *x509.Certificate
	if siteDir != "" {
		err = site.WriteDefault(siteDir)
	}
	if err == nil {
		leaf, err = issuer.Issue(ctx, request)
	}
	if err != nil {
		var coded *certificate.Error
		if !errors.As(err, &coded) {
			coded = &certificate.Error{ErrorCode: certificate.CodeFailed, Detail: err.Error()}
		}
		result.Code, result.Detail = coded.ErrorCode, coded.Detail
	} else {
		result.NotAfter = leaf.NotAfter.UTC()
		if settings, err := issuer.Settings(); err == nil && settings != nil {
			result.Terms = settings.Terms
		}
	}
	return json.NewEncoder(out).Encode(result)
}
