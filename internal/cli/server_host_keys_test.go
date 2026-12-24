package cli

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"net"
	"strings"
	"testing"

	cryptossh "golang.org/x/crypto/ssh"
)

func TestReadHostKeysWithoutKeyscan(t *testing.T) {
	config := &cryptossh.ServerConfig{NoClientAuth: true}
	want := map[string]bool{}
	_, edKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []any{edKey, ecKey} {
		signer, err := cryptossh.NewSignerFromKey(key)
		if err != nil {
			t.Fatal(err)
		}
		config.AddHostKey(signer)
		want[cryptossh.FingerprintSHA256(signer.PublicKey())] = true
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	loggedIn := make(chan bool, 8)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				_, _, _, err := cryptossh.NewServerConn(conn, config)
				loggedIn <- err == nil
				_ = conn.Close()
			}()
		}
	}()

	address := listener.Addr().String()
	keys, err := readHostKeys(context.Background(), address)
	if err != nil || len(keys) != len(want) {
		t.Fatalf("keys %+v, %v", keys, err)
	}
	_, port, _ := net.SplitHostPort(address)
	for _, key := range keys {
		if !want[key.Fingerprint] {
			t.Errorf("unknown fingerprint %s", key.Fingerprint)
		}
		// The line goes into known_hosts, where ssh looks for a non-standard port in this form.
		if _, hosts, _, _, _, err := cryptossh.ParseKnownHosts([]byte(key.Line)); err != nil || len(hosts) != 1 || hosts[0] != "[127.0.0.1]:"+port {
			t.Errorf("line %q: %v, %v", key.Line, hosts, err)
		}
	}
	for range 3 {
		if <-loggedIn {
			t.Error("the scan logged in")
		}
	}

	_ = listener.Close()
	if _, err := readHostKeys(context.Background(), address); err == nil || !strings.Contains(err.Error(), "SSH_HOST_UNREACHABLE") {
		t.Errorf("closed port: %v", err)
	}
}
