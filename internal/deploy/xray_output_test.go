package deploy

import (
	"context"
	"errors"
	"strings"
	"testing"

	"xraykeeper/internal/ssh"
)

type refusingRunner struct{ stdout string }

func (r refusingRunner) Exec(_ context.Context, _ ssh.Config, cmd string) (ssh.Result, error) {
	if strings.Contains(cmd, "run -test -config") {
		return ssh.Result{Stdout: r.stdout}, errors.New(`ssh exec on example-host failed: exit status 23 (stderr="")`)
	}
	return ssh.Result{}, nil
}

func (r refusingRunner) ExecFile(context.Context, ssh.Config, string, string) (ssh.Result, error) {
	return ssh.Result{}, nil
}

func TestDeployRemoteRepeatsWhatXraySaysWithoutSecrets(t *testing.T) {
	key := strings.Repeat("example-", 5) + "key" // as long as an X25519 key
	long := strings.Repeat("[Info] infra/conf/serial: Reading config\n", 100)
	err := DeployRemote(context.Background(), refusingRunner{long +
		"Failed to start: main: failed to create server > User dan@global already exists. " +
		"> invalid \"privateKey\": " + key + " > 11111111-1111-4111-8111-111111111111\n"}, ssh.Config{Host: "example-host"})
	if err == nil {
		t.Fatal("the deploy succeeded")
	}
	text := err.Error()
	for _, want := range []string{"exit status 23", "Failed to start", "already exists"} {
		if !strings.Contains(text, want) {
			t.Fatalf("error misses %q: %s", want, text)
		}
	}
	for _, secret := range []string{key, "11111111-1111", "dan@global"} {
		if strings.Contains(text, secret) {
			t.Fatalf("error holds %q: %s", secret, text)
		}
	}
	if len(text) > 1100 {
		t.Fatalf("error has %d characters", len(text))
	}
	var applied *AppliedError
	if errors.As(err, &applied) {
		t.Fatal("a refused configuration counts as applied")
	}
}
