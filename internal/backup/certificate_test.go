package backup

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/deploy"
)

// writeCertificate fills a stack directory with a certificate that is valid for these days. The
// state of its renewal names it, to see that nothing is mixed.
func writeCertificate(t *testing.T, stack, name string, days int, fits bool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"vpn.example.test"}, NotBefore: time.Now().AddDate(0, 0, -60), NotAfter: time.Now().AddDate(0, 0, days)}
	chain, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	if !fits {
		if key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
			t.Fatal(err)
		}
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	for file, data := range map[string][]byte{
		"certs/fullchain.pem":         pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: chain}),
		"certs/privkey.pem":           pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}),
		"certs/renewal/settings.json": []byte(name),
		"certs/" + name:               nil,
	} {
		path := filepath.Join(stack, file)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRemoteRestoreKeepsTheCertificateThatIsValidLonger(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX tools")
	}
	for _, tool := range []string{"sha256sum", "openssl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("requires " + tool)
		}
	}
	const none = -1000
	for name, tc := range map[string]struct {
		live, saved int // days; none for no certificate
		liveFits    bool
		want        string
		returns     bool // the return after a failed operation, without a new backup
	}{
		"renewed after the backup":      {live: 80, saved: 20, liveFits: true, want: "live"},
		"return after a renewal":        {live: 80, saved: 20, liveFits: true, want: "live", returns: true},
		"backup from before the first":  {live: 80, saved: none, liveFits: true, want: "live"},
		"ended on the server":           {live: -1, saved: 20, liveFits: true, want: "saved"},
		"server without a certificate":  {live: none, saved: 20, liveFits: true, want: "saved"},
		"key of the server is another":  {live: 80, saved: 20, want: "saved"},
		"the backup has the longer one": {live: 20, saved: 80, liveFits: true, want: "saved"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			live, backups, bin, source := filepath.Join(dir, "live"), filepath.Join(dir, "backups"), filepath.Join(dir, "bin"), filepath.Join(dir, "source")
			for _, path := range []string{live, backups, bin, filepath.Join(source, "stack", "xray")} {
				if err := os.MkdirAll(path, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			files := map[string]string{
				filepath.Join(live, "docker-compose.yml"):             "live",
				filepath.Join(source, "stack", "docker-compose.yml"):  "saved",
				filepath.Join(source, "stack", "xray", "config.json"): `"/etc/xray/certs/fullchain.pem"`,
				filepath.Join(bin, "sudo"):                            "#!/bin/sh\n[ \"$1\" = -n ] && shift\ncase \"$1 $2\" in\n\"install -d\") exec mkdir -p \"$9\" ;;\n\"docker volume\"|\"docker compose\") exit 0 ;;\nesac\nexec \"$@\"\n",
				filepath.Join(bin, "mv"):                              "#!/bin/sh\n[ \"$1\" = -T ] && shift\nexec /bin/mv \"$@\"\n",
				filepath.Join(bin, "find"):                            "#!/bin/sh\nexit 0\n",
			}
			if runtime.GOOS == "darwin" {
				files[filepath.Join(bin, "date")] = "#!/bin/sh\n[ \"$1\" = -d ] && exec /bin/date -j -f '%b %e %T %Y %Z' \"$2\" \"$3\"\nexec /bin/date \"$@\"\n"
			}
			for path, data := range files {
				if err := os.WriteFile(path, []byte(data), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if tc.live != none {
				writeCertificate(t, live, "live", tc.live, tc.liveFits)
			}
			if tc.saved != none {
				writeCertificate(t, filepath.Join(source, "stack"), "saved", tc.saved, true)
			}
			archive := filepath.Join(backups, "fixture-1.tgz")
			if out, err := exec.Command("tar", "-czf", archive, "-C", source, ".").CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			snapshot := filepath.Join(backups, "fixture-2.tgz")
			if tc.returns {
				snapshot = ""
			}
			script := strings.NewReplacer(deploy.RemoteBackupDir, backups, deploy.RemoteDir, live).Replace(buildRemoteRestoreScript(archive, snapshot))
			command := exec.Command("sh", "-c", script)
			command.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			out, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			if compose, _ := os.ReadFile(filepath.Join(live, "docker-compose.yml")); string(compose) != "saved" {
				t.Error("the backup was not restored")
			}
			settings, _ := os.ReadFile(filepath.Join(live, "certs/renewal/settings.json"))
			if string(settings) != tc.want {
				t.Errorf("the server has the certificate %q, want %q", settings, tc.want)
			}
			for _, other := range []string{"live", "saved"} {
				if _, err := os.Stat(filepath.Join(live, "certs", other)); (err == nil) != (other == tc.want) {
					t.Errorf("files of the two certificates are mixed: %s, %v", other, err)
				}
			}
			notes := strings.Join(certificateNotes(string(out), "main"), "\n")
			if strings.Contains(notes, "keeps its TLS certificate") != (tc.want == "live") {
				t.Errorf("notes: %s", notes)
			}
			if !strings.Contains(notes, "xraykeeper deploy main") {
				t.Errorf("nothing renews the certificate, and the notes do not say it: %s", notes)
			}
		})
	}
}
