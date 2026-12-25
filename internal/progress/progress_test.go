package progress

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestReportersChainAndStepTimesFailures(t *testing.T) {
	var outer, inner []Event
	ctx := With(context.Background(), func(e Event) { outer = append(outer, e) })
	ctx = With(ctx, func(e Event) { inner = append(inner, e) })
	err := Step(ctx, "main", "config.persist", func() error { return errors.New("ssh to 198.51.100.7 failed") })
	if err == nil || len(inner) != 2 || len(outer) != 2 {
		t.Fatalf("events inner=%d outer=%d err=%v", len(inner), len(outer), err)
	}
	if inner[0].State != Started || inner[1].State != Failed || inner[1].Message != "ssh to [address] failed" || inner[1].At.IsZero() {
		t.Fatalf("unexpected events %+v", inner)
	}
	if got := Message(errors.New(strings.Repeat("x", 500))); len(got) != 243 {
		t.Fatalf("message not shortened: %d", len(got))
	}
}

func TestStepWithoutReporterOnlyRuns(t *testing.T) {
	ran := false
	if err := Step(context.Background(), "main", "x", func() error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("step: %v %v", ran, err)
	}
	Emit(context.Background(), Event{Step: "x"})
}

func TestWriterPrintsOneLinePerEvent(t *testing.T) {
	var out bytes.Buffer
	ctx := With(context.Background(), Writer(&out))
	_ = Step(ctx, "main", "policy.users", func() error { return nil })
	Retry(ctx, "main", "policy.quota", 2, errors.New("agent not ready"))
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 || lines[0] != "progress: policy.users server=main started" || !strings.HasPrefix(lines[1], "progress: policy.users server=main succeeded in ") || lines[2] != "progress: policy.quota server=main retrying attempt=2: agent not ready" {
		t.Fatalf("unexpected output:\n%s", out.String())
	}
}

func TestMessageHidesHostsAndAddresses(t *testing.T) {
	cases := map[string]string{
		"ssh: connect to host node-1.example.net port 22: timed out": "ssh: connect to host [host] port 22: timed out",
		"dial tcp 2001:db8::1 port 443: refused":                     "dial tcp [address] port 443: refused",
		"dial fe80:0:0:0:200:f8ff:fe21:67cf: no route":               "dial [address]: no route",
		"write /opt/xraykeeper/xray/config.json: permission denied":  "write /opt/xraykeeper/xray/config.json: permission denied",
		"at 12:30:45 the agent returned 502":                         "at 12:30:45 the agent returned 502",
		"route 2001:db8:: unreachable, net 2001:db8::/32.":           "route [address] unreachable, net [address]/32.",
		"fetch https://get.example.sh/install.sh failed":             "fetch https://[host]/install.sh failed",
		"open /var/lib/xraykeeper.d/state.sqlite: busy":              "open /var/lib/xraykeeper.d/state.sqlite: busy",
		"config.persist: context.DeadlineExceeded":                   "config.persist: context.DeadlineExceeded",
		"run ./scripts/setup.sh":                                     "run ./scripts/setup.sh",
	}
	for in, want := range cases {
		if got := Message(errors.New(in)); got != want {
			t.Errorf("Message(%q) = %q, want %q", in, got, want)
		}
	}
	got := Message(errors.New("a" + strings.Repeat("é", 200)))
	if !utf8.ValidString(got) || !strings.HasSuffix(got, "...") {
		t.Fatalf("cut message is not valid UTF-8: %q", got)
	}
}
