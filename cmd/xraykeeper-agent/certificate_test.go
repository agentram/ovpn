package main

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"xraykeeper/internal/certificate"
)

func TestCertificateIssuePrintsFailureWithCode(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	dir := t.TempDir()
	var out bytes.Buffer
	err = runCertificate([]string{
		"issue", "--dir", filepath.Join(dir, "certs"), "--site-dir", filepath.Join(dir, "site"), "--gid", strconv.Itoa(os.Getegid()),
		"--listen", busy.Addr().String(), "--domain", "vpn.example.test", "--directory", "https://127.0.0.1:1/directory", "--accept-terms",
	}, &out)
	if err != nil {
		t.Fatal(err)
	}
	var result certificate.Result
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || result.Code != certificate.CodePortBusy || result.Detail == "" {
		t.Fatalf("%s, %v", out.String(), err)
	}
	if page, err := os.ReadFile(filepath.Join(dir, "site", "index.html")); err != nil || len(page) == 0 {
		t.Error("the web server of the TLS profile has no page:", err)
	}
}

func TestCertificateRejectsWrongArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"other"}, {"issue"}, {"issue", "--domain", "vpn.example.test", "--directory-ca", "%"}} {
		if err := runCertificate(args, &bytes.Buffer{}); err == nil {
			t.Errorf("%q was accepted", args)
		}
	}
}
