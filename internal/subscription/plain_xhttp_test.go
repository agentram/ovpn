package subscription

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var managedKey = strings.Repeat("a", 64)

const plainLink = "vless://11111111-1111-1111-1111-111111111111@vpn.example.net:13179?encryption=none&security=none&type=xhttp&path=%2F&mode=auto#plain"

func delivered(t *testing.T, h *Handler, path string) string {
	t.Helper()
	w := request(h, http.MethodGet, path)
	raw, err := base64.StdEncoding.DecodeString(w.Body.String())
	if w.Code != http.StatusOK || err != nil {
		t.Fatalf("%d for a subscription, %v", w.Code, err)
	}
	return string(raw)
}

func TestLinkSubscriptionLeavesPlainXHTTPToOTunnel(t *testing.T) {
	_, store, handler := openFixture(t)
	other := strings.ReplaceAll(plainLink, "vpn.example.net", "other.example.net")
	entries := []Entry{{Link: fixtureLink, NodeID: 1}, {Link: plainLink, NodeID: 1}, {Link: other, NodeID: 2}}
	id, token, err := store.PublishManaged("", "alice", managedKey, entries, nil, false, false)
	if err != nil {
		t.Fatal(err)
	}
	path := "/sub/" + id + "/" + token
	// The second server has nothing else to offer.
	filtered := fixtureLink + "\n" + other + "\n"
	if got := delivered(t, handler, path); got != filtered {
		t.Fatalf("link delivers:\n%s", got)
	}
	full, err := Encode(entries, time.Now(), "base64")
	if err != nil {
		t.Fatal(err)
	}
	// `xraykeeper subscription list` shows this revision.
	if got := request(handler, http.MethodGet, path).Header().Get("OVPN-Subscription-Revision"); got != ProfileRevision(string(full)) {
		t.Fatal("the revision differs from the published list")
	}

	handler.invites, err = OpenInvites(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := store.Read(id)
	if err != nil {
		t.Fatal(err)
	}
	if !bundle.OmitsPlainXHTTP() {
		t.Fatal("the bundle does not report the missing profile")
	}
	code, session := issueFixture(t, handler.invites, bundle, time.Now()), newToken()
	if status := postActivation(handler, code, session); status != http.StatusNoContent {
		t.Fatalf("activation returned %d", status)
	}
	device := "/device/" + tokenHash(code) + "/" + session
	if got := delivered(t, handler, device); got != fixtureLink+"\n"+plainLink+"\n"+other+"\n" {
		t.Fatalf("XrayKeeper Tunnel gets:\n%s", got)
	}

	// A refresh keeps the choice, also after a time without any profile.
	for _, next := range [][]Entry{nil, entries} {
		if _, _, err := store.PublishManaged(id, "alice", managedKey, next, nil, false, false); err != nil {
			t.Fatal(err)
		}
	}
	if got := delivered(t, handler, path); got != filtered {
		t.Fatalf("after a refresh the link delivers:\n%s", got)
	}
	if err := store.OfferPlainXHTTP(id, true); err != nil {
		t.Fatal(err)
	}
	if got := delivered(t, handler, path); !strings.Contains(got, plainLink) {
		t.Fatal("the operator asked for the profile and does not get it")
	}
}

func TestExistingSubscriptionsKeepPlainXHTTP(t *testing.T) {
	dir, store, handler := openFixture(t)
	entries := []Entry{{Link: fixtureLink, NodeID: 1}, {Link: plainLink, NodeID: 1}}
	id, token, err := store.PublishManaged("", "alice", managedKey, entries, nil, false, false)
	if err != nil {
		t.Fatal(err)
	}
	// Earlier releases saved no choice.
	file := filepath.Join(dir, id+".json")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "omit_plain_xhttp")
	raw, _ = json.Marshal(fields)
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.PublishManaged(id, "alice", managedKey, entries, nil, false, false); err != nil {
		t.Fatal(err)
	}
	if got := delivered(t, handler, "/sub/"+id+"/"+token); !strings.Contains(got, plainLink) {
		t.Fatal("an existing subscription lost the profile")
	}

	// Lists that the operator selects stay complete.
	id, token, err = store.Publish("", "alice", "", entries, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := delivered(t, handler, "/sub/"+id+"/"+token); !strings.Contains(got, plainLink) {
		t.Fatal("a published list lost the profile")
	}
}

func TestRestoredLinkKeepsItsPlainXHTTPChoice(t *testing.T) {
	_, store, _ := openFixture(t)
	entries := []Entry{{Link: fixtureLink, NodeID: 1}, {Link: plainLink, NodeID: 1}}
	id, _, err := store.PublishManaged("", "alice", managedKey, entries, nil, false, false)
	if err != nil {
		t.Fatal(err)
	}
	before, err := store.Read(id)
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := store.PublishManaged(id, "alice", managedKey, entries, nil, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.OfferPlainXHTTP(id, true); err != nil {
		t.Fatal(err)
	}
	if err := store.RestoreManagedRotation(before, token); err != nil {
		t.Fatal(err)
	}
	if after, err := store.Read(id); err != nil || !after.OmitsPlainXHTTP() {
		t.Fatalf("the choice of a failed link stayed: %v", err)
	}
}

func TestOnlyUnprotectedXHTTPIsPlain(t *testing.T) {
	for link, want := range map[string]bool{
		plainLink:   true,
		fixtureLink: false,
		strings.Replace(plainLink, "encryption=none", "encryption=mlkem768x25519plus.native.0rtt.example", 1): false,
		strings.Replace(plainLink, "security=none", "security=tls", 1):                                        false,
	} {
		if plainXHTTP(link) != want {
			t.Fatalf("plain = %v for %s", !want, link)
		}
	}
}
