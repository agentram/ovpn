package cli

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"ovpn/internal/model"
	"ovpn/internal/subscription"
)

// subscriptionLab drives managed subscriptions through installation changes the way the
// operation coordinator does: local state changes, a verified deploy saves the applied
// server, and a refresh republishes every managed bundle.
type subscriptionLab struct {
	t           *testing.T
	app         *App
	store       *subscription.Store
	id          string
	token       string
	unreachable map[string]bool
	// emptyRuntime lists nodes whose runtime reports no user identities.
	emptyRuntime map[string]bool
	// staleRuntime lists nodes whose runtime reports every stored user as active, like a
	// runtime restored from an archive taken before a revocation.
	staleRuntime map[string]bool
	// quota sets the rolling quota report for alice per node.
	quota map[string]labQuota
	// reportTime is the runtime report time; empty means unknown.
	reportTime string
}

type labQuota struct {
	quota, used int64
	blocked     bool
}

const (
	reality  = model.TransportProfileRealityTCPVision
	selfSNI  = model.TransportProfileTLSSelfSNIWeb
	encXHTTP = model.TransportProfileVLESSEncXHTTP
	plain    = model.TransportProfilePlainXHTTP
)

func newSubscriptionLab(t *testing.T) *subscriptionLab {
	t.Helper()
	app := newTestAppWithLinkedUser(t)
	lab := &subscriptionLab{t: t, app: app, unreachable: map[string]bool{}, emptyRuntime: map[string]bool{}, staleRuntime: map[string]bool{}, quota: map[string]labQuota{}}
	// Every reachable node reports the users stored for it as active runtime identities.
	app.remoteHTTPHook = func(srv model.Server, _, _ string, _ any) ([]byte, error) {
		if lab.unreachable[srv.Name] {
			return nil, errors.New("node unreachable")
		}
		users, err := app.store.ListUsers(app.ctx, srv.ID)
		if err != nil {
			return nil, err
		}
		report := model.UserStatusResponse{Time: "now", Users: []model.UserAccessStatus{}}
		if lab.reportTime != "" {
			report.Time = lab.reportTime
		}
		if lab.emptyRuntime[srv.Name] {
			users = nil
		}
		for _, user := range users {
			row := model.UserAccessStatus{
				Username: user.Username, UUID: user.UUID,
				EffectiveEnabled: lab.staleRuntime[srv.Name] || effectiveUserEnabled(user), HasRuntimeIdentity: true,
			}
			if q, ok := lab.quota[srv.Name]; ok && user.Username == "alice" {
				row.QuotaPolicyKnown, row.QuotaEnabled = true, true
				row.Window30DQuotaByte, row.Window30DUsageByte, row.BlockedByQuota = q.quota, q.used, q.blocked
			}
			report.Users = append(report.Users, row)
		}
		return json.Marshal(report)
	}
	if err := os.MkdirAll(app.managedBundleDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := subscription.Open(app.managedBundleDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	lab.store = store
	return lab
}

func (l *subscriptionLab) server(name string) model.Server {
	l.t.Helper()
	srv, err := l.app.store.GetServerByName(l.app.ctx, name)
	if err != nil {
		l.t.Fatal(err)
	}
	return *srv
}

// configure sets the server's profiles in local state only, like `server profile enable|disable`.
func (l *subscriptionLab) configure(name string, profiles ...string) {
	l.t.Helper()
	srv := l.server(name)
	srv.PrimaryProfile = profiles[0]
	srv.EnabledProfiles = strings.Join(profiles, ",")
	if srv.IsTransportProfileEnabled(encXHTTP) {
		srv.VLESSClientEncryption = testVLESSClientEncryption
		srv.VLESSServerDecryption = testVLESSServerDecryption
	}
	if err := l.app.store.UpdateServer(l.app.ctx, &srv); err != nil {
		l.t.Fatal(err)
	}
}

// operate runs the coordinator's subscription step after a verified server operation.
func (l *subscriptionLab) operate(action, name string) {
	l.t.Helper()
	l.app.operationTarget = l.server(name).ID
	defer func() { l.app.operationTarget = 0 }()
	if err := l.app.updateSubscriptionsAfter(action); err != nil {
		l.t.Fatal(err)
	}
	l.sync()
}

func (l *subscriptionLab) deploy(name string) { l.t.Helper(); l.operate("deploy", name) }

func (l *subscriptionLab) publish(name string) {
	l.t.Helper()
	if err := l.app.store.SetSubscriptionNode(l.app.ctx, l.server(name).ID, true); err != nil {
		l.t.Fatal(err)
	}
}

func (l *subscriptionLab) sync() {
	l.t.Helper()
	if err := l.app.syncManagedSubscriptions(); err != nil {
		l.t.Fatal(err)
	}
}

// issue publishes alice's managed subscription from the current verified state.
func (l *subscriptionLab) issue() {
	l.t.Helper()
	user, err := l.app.store.GetUser(l.app.ctx, l.server("main").ID, "alice")
	if err != nil {
		l.t.Fatal(err)
	}
	owner := subscription.Bundle{Owner: "alice", ManagedKey: subscriptionIdentity(user.UUID)}
	nodes, err := l.app.loadSubscriptionNodes()
	if err != nil {
		l.t.Fatal(err)
	}
	entries, err := l.app.managedEntries(owner, nodes, nil)
	if err != nil {
		l.t.Fatal(err)
	}
	status, err := l.app.managedStatus(owner, nodes, entries, time.Now())
	if err != nil {
		l.t.Fatal(err)
	}
	l.id, l.token, err = l.store.PublishManaged("", owner.Owner, owner.ManagedKey, entries, status, false, false)
	if err != nil {
		l.t.Fatal(err)
	}
}

func (l *subscriptionLab) bundle() subscription.Bundle {
	l.t.Helper()
	bundle, err := l.store.Read(l.id)
	if err != nil {
		l.t.Fatal(err)
	}
	return bundle
}

// names returns the client-visible labels in delivery order.
func (l *subscriptionLab) names() []string {
	l.t.Helper()
	var names []string
	for _, entry := range l.bundle().Entries {
		u, err := url.Parse(entry.Link)
		if err != nil {
			l.t.Fatal(err)
		}
		names = append(names, u.Fragment)
	}
	return names
}

// routes maps each label to its connection link without the label. Clients keep a selection
// while this part of the link stays the same.
func (l *subscriptionLab) routes() map[string]string {
	l.t.Helper()
	routes := map[string]string{}
	for _, entry := range l.bundle().Entries {
		route, label, _ := strings.Cut(entry.Link, "#")
		name, err := url.PathUnescape(label)
		if err != nil {
			l.t.Fatal(err)
		}
		routes[name] = route
	}
	return routes
}

func (l *subscriptionLab) expectNames(want ...string) {
	l.t.Helper()
	if got := l.names(); !reflect.DeepEqual(got, want) {
		l.t.Fatalf("published profiles = %q, want %q", got, want)
	}
}

func (l *subscriptionLab) expectStableRoutes(before map[string]string, except ...string) {
	l.t.Helper()
	skip := map[string]bool{}
	for _, name := range except {
		skip[name] = true
	}
	after := l.routes()
	for name, route := range before {
		if skip[name] {
			continue
		}
		if current, ok := after[name]; ok && current != route {
			l.t.Fatalf("connection link of %q changed", name)
		}
	}
}

func (l *subscriptionLab) addServer(name string, profiles ...string) {
	l.t.Helper()
	addSubscriptionServer(l.t, l.app, name, true)
	l.configure(name, profiles...)
}

func TestManagedSubscriptionProfileSetsOnOneServer(t *testing.T) {
	for _, tc := range []struct {
		name     string
		profiles []string
		want     []string
	}{
		{"default profile", []string{reality}, []string{"main · REALITY"}},
		{"plain XHTTP only", []string{plain}, []string{"main · Plain XHTTP"}},
		{"REALITY and plain XHTTP", []string{reality, plain}, []string{"main · REALITY", "main · Plain XHTTP"}},
		{"primary plain XHTTP stays last", []string{plain, encXHTTP}, []string{"main · Encrypted XHTTP", "main · Plain XHTTP"}},
		{"all profiles with TLS", []string{plain, selfSNI, encXHTTP}, []string{"main · TLS", "main · Encrypted XHTTP", "main · Plain XHTTP"}},
		{"all profiles with REALITY", []string{reality, encXHTTP, plain}, []string{"main · REALITY", "main · Encrypted XHTTP", "main · Plain XHTTP"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lab := newSubscriptionLab(t)
			lab.configure("main", tc.profiles...)
			lab.publish("main")
			lab.deploy("main")
			lab.issue()
			lab.expectNames(tc.want...)
			for _, entry := range lab.bundle().Entries {
				if !strings.Contains(entry.Link, "@example.com:") {
					t.Fatalf("link does not use the server domain")
				}
			}
		})
	}
}

func TestManagedSubscriptionSeveralServersWithDifferentProfiles(t *testing.T) {
	lab := newSubscriptionLab(t)
	lab.configure("main", reality, plain)
	lab.addServer("edge", selfSNI)
	lab.addServer("alpha", encXHTTP, plain)
	for _, name := range []string{"main", "edge", "alpha"} {
		lab.publish(name)
		lab.deploy(name)
	}
	lab.issue()
	lab.expectNames(
		"alpha · Encrypted XHTTP", "alpha · Plain XHTTP",
		"edge · TLS",
		"main · REALITY", "main · Plain XHTTP",
	)
	routes := lab.routes()
	for name, host := range map[string]string{"alpha · Plain XHTTP": "alpha.example.net", "edge · TLS": "edge.example.net", "main · REALITY": "example.com"} {
		if !strings.Contains(routes[name], "@"+host+":") {
			t.Fatalf("%s does not point at %s", name, host)
		}
	}

	// A server that is not opted in, or has no verified deploy yet, is never published.
	lab.addServer("hidden", reality)
	lab.deploy("hidden")
	lab.addServer("pending", reality)
	lab.publish("pending")
	lab.sync()
	if len(lab.bundle().Entries) != 5 {
		t.Fatalf("unpublished or undeployed server was added: %q", lab.names())
	}
}

func TestManagedSubscriptionFollowsVerifiedProfileChanges(t *testing.T) {
	lab := newSubscriptionLab(t)
	lab.configure("main", reality)
	lab.publish("main")
	lab.deploy("main")
	lab.issue()
	first := lab.bundle()
	before := lab.routes()

	// Enabling a profile changes nothing until it is deployed.
	lab.configure("main", reality, plain)
	lab.sync()
	lab.expectNames("main · REALITY")
	lab.deploy("main")
	lab.expectNames("main · REALITY", "main · Plain XHTTP")
	lab.expectStableRoutes(before)

	lab.configure("main", reality, encXHTTP, plain)
	lab.deploy("main")
	lab.expectNames("main · REALITY", "main · Encrypted XHTTP", "main · Plain XHTTP")
	lab.expectStableRoutes(before)

	// Disabling leaves no stale profile behind once deployed.
	lab.configure("main", reality, encXHTTP)
	lab.sync()
	lab.expectNames("main · REALITY", "main · Encrypted XHTTP", "main · Plain XHTTP")
	lab.deploy("main")
	lab.expectNames("main · REALITY", "main · Encrypted XHTTP")
	lab.expectStableRoutes(before)

	// Switching REALITY for TLS keeps the remaining profile.
	lab.configure("main", selfSNI, encXHTTP)
	lab.deploy("main")
	lab.expectNames("main · TLS", "main · Encrypted XHTTP")
	lab.expectStableRoutes(before)

	if last := lab.bundle(); last.TokenHash != first.TokenHash || last.ID != first.ID {
		t.Fatal("profile changes rotated the subscription link")
	}
}

func TestManagedSubscriptionFollowsServerLifecycle(t *testing.T) {
	lab := newSubscriptionLab(t)
	lab.configure("main", selfSNI, plain)
	lab.publish("main")
	lab.deploy("main")
	lab.issue()
	first := lab.bundle()
	before := lab.routes()

	// Adding a server publishes it only after opt-in and a verified deploy.
	lab.addServer("second", reality)
	lab.publish("second")
	lab.sync()
	lab.expectNames("main · TLS", "main · Plain XHTTP")
	lab.deploy("second")
	lab.expectNames("main · TLS", "main · Plain XHTTP", "second · REALITY")
	lab.expectStableRoutes(before)

	// A redeploy without changes leaves the published bundle untouched.
	unchanged := lab.bundle()
	lab.deploy("second")
	if !reflect.DeepEqual(unchanged, lab.bundle()) {
		t.Fatal("redeploy without changes rewrote the bundle")
	}

	// An address change that keeps the domain keeps every link.
	srv := lab.server("second")
	srv.Host = "192.0.2.20"
	if err := lab.app.store.UpdateServer(lab.app.ctx, &srv); err != nil {
		t.Fatal(err)
	}
	lab.deploy("second")
	lab.expectNames("main · TLS", "main · Plain XHTTP", "second · REALITY")
	lab.expectStableRoutes(before)

	// Moving the domain changes only that server's links, and only after the new host is deployed.
	beforeMove := lab.routes()
	srv = lab.server("second")
	srv.Host, srv.Domain = "192.0.2.21", "192.0.2.21"
	if err := lab.app.store.UpdateServer(lab.app.ctx, &srv); err != nil {
		t.Fatal(err)
	}
	lab.sync()
	if !reflect.DeepEqual(beforeMove, lab.routes()) {
		t.Fatal("links moved before the new host was deployed")
	}
	lab.deploy("second")
	moved := lab.routes()
	if !strings.Contains(moved["second · REALITY"], "@192.0.2.21:443") {
		t.Fatal("moved server still points at the old domain")
	}
	lab.expectStableRoutes(beforeMove, "second · REALITY")

	// An unreachable node keeps its last links; it never gains new ones.
	lab.unreachable["second"] = true
	lab.configure("second", reality, plain)
	if err := lab.app.store.SaveAppliedSubscriptionNode(lab.app.ctx, lab.server("second")); err != nil {
		t.Fatal(err)
	}
	if err := lab.app.syncManagedSubscriptions(); err == nil || !strings.Contains(err.Error(), "SUBSCRIPTION_NODE_UNAVAILABLE") {
		t.Fatalf("unreachable node was not reported: %v", err)
	}
	lab.expectNames("main · TLS", "main · Plain XHTTP", "second · REALITY")
	lab.unreachable["second"] = false
	lab.sync()
	lab.expectNames("main · TLS", "main · Plain XHTTP", "second · REALITY", "second · Plain XHTTP")

	// Opting out and removing servers drop their profiles and keep the subscription link.
	if err := lab.app.store.SetSubscriptionNode(lab.app.ctx, lab.server("second").ID, false); err != nil {
		t.Fatal(err)
	}
	lab.sync()
	lab.expectNames("main · TLS", "main · Plain XHTTP")
	lab.publish("second")
	lab.deploy("second")
	if err := lab.app.store.DeleteServerByName(lab.app.ctx, "second"); err != nil {
		t.Fatal(err)
	}
	if err := lab.app.updateSubscriptionsAfter("server.remove"); err != nil {
		t.Fatal(err)
	}
	lab.expectNames("main · TLS", "main · Plain XHTTP")
	lab.expectStableRoutes(before)

	// A restore rolls the running node back and keeps its verified profiles published.
	lab.operate("server.restore", "main")
	lab.expectNames("main · TLS", "main · Plain XHTTP")
	lab.expectStableRoutes(before)
	// Users missing from the restored runtime are still withdrawn.
	lab.emptyRuntime["main"] = true
	lab.operate("server.restore", "main")
	if len(lab.bundle().Entries) != 0 {
		t.Fatal("user without a runtime identity stayed published after restore")
	}
	lab.emptyRuntime["main"] = false
	lab.sync()
	lab.expectNames("main · TLS", "main · Plain XHTTP")

	// Cleanup removes the runtime and withdraws the node until its next verified deploy.
	lab.operate("server.cleanup", "main")
	if len(lab.bundle().Entries) != 0 {
		t.Fatal("cleaned up node stayed published")
	}
	lab.deploy("main")
	lab.expectNames("main · TLS", "main · Plain XHTTP")
	lab.expectStableRoutes(before)
	if last := lab.bundle(); last.TokenHash != first.TokenHash || last.ID != first.ID {
		t.Fatal("server changes rotated the subscription link")
	}
}

func TestManagedSubscriptionFollowsUserAccessPerServer(t *testing.T) {
	lab := newSubscriptionLab(t)
	lab.configure("main", reality)
	lab.addServer("second", plain)
	for _, name := range []string{"main", "second"} {
		lab.publish(name)
		lab.deploy(name)
	}
	lab.issue()
	lab.expectNames("main · REALITY", "second · Plain XHTTP")

	user, err := lab.app.store.GetUser(lab.app.ctx, lab.server("second").ID, "alice")
	if err != nil {
		t.Fatal(err)
	}
	user.Enabled = false
	if err := lab.app.store.UpdateUser(lab.app.ctx, user); err != nil {
		t.Fatal(err)
	}
	lab.sync()
	lab.expectNames("main · REALITY")
	user.Enabled = true
	if err := lab.app.store.UpdateUser(lab.app.ctx, user); err != nil {
		t.Fatal(err)
	}
	lab.sync()
	lab.expectNames("main · REALITY", "second · Plain XHTTP")

	// A user recreated under the same name has a new identity and never inherits the bundle.
	if err := lab.app.store.DeleteUser(lab.app.ctx, user.ServerID, user.Username); err != nil {
		t.Fatal(err)
	}
	user.ID, user.UUID = 0, "22222222-2222-2222-2222-222222222222"
	if err := lab.app.store.AddUser(lab.app.ctx, user); err != nil {
		t.Fatal(err)
	}
	lab.sync()
	lab.expectNames("main · REALITY")
}

func TestManagedSubscriptionSyncIsStableWithExpiry(t *testing.T) {
	lab := newSubscriptionLab(t)
	lab.configure("main", reality, plain)
	main := lab.server("main")
	user, err := lab.app.store.GetUser(lab.app.ctx, main.ID, "alice")
	if err != nil {
		t.Fatal(err)
	}
	expiry := time.Now().Add(30 * 24 * time.Hour).UTC().Truncate(time.Second)
	user.ExpiryDate = &expiry
	if err := lab.app.store.UpdateUser(lab.app.ctx, user); err != nil {
		t.Fatal(err)
	}
	lab.publish("main")
	lab.deploy("main")
	lab.issue()
	first := lab.bundle()
	lab.sync()
	if second := lab.bundle(); !reflect.DeepEqual(first, second) {
		t.Fatal("sync without changes rewrote a bundle with an expiry date")
	}
}

func TestManagedSubscriptionLabelsWithPartialProfileSets(t *testing.T) {
	lab := newSubscriptionLab(t)
	lab.configure("main", selfSNI, plain)
	lab.addServer("second", encXHTTP)
	for _, name := range []string{"main", "second"} {
		lab.publish(name)
		lab.deploy(name)
	}
	lab.issue()
	before := lab.routes()
	labels := `{
		"main": {"name": "Node 1", "profiles": {"vless-reality-tcp-vision": "Main", "vless-xhttp-plain": "Backup"}},
		"second": {"profiles": {"vless-tcp-tls-selfsni-web": "Unused"}},
		"retired": {"name": "Gone"}
	}`
	if err := os.WriteFile(filepath.Join(lab.app.dataDir, "delivery", subscriptionLabelsFile), []byte(labels), 0o600); err != nil {
		t.Fatal(err)
	}
	lab.sync()
	lab.expectNames("Node 1 · TLS", "Node 1 · Backup", "second · Encrypted XHTTP")
	after := lab.routes()
	for old, renamed := range map[string]string{"main · TLS": "Node 1 · TLS", "main · Plain XHTTP": "Node 1 · Backup", "second · Encrypted XHTTP": "second · Encrypted XHTTP"} {
		if before[old] != after[renamed] {
			t.Fatalf("renaming %q changed its connection link", old)
		}
	}
}

func TestManagedSubscriptionHAProxyEntrypoint(t *testing.T) {
	lab := newSubscriptionLab(t)
	lab.configure("main", reality)
	lab.addServer("backend-2", reality)
	lab.addServer("entry", reality, plain)
	entry := lab.server("entry")
	entry.Role, entry.ProxyPreset, entry.Domain = model.ServerRoleProxy, "ru", "entry.example.org"
	if err := lab.app.store.UpdateServer(lab.app.ctx, &entry); err != nil {
		t.Fatal(err)
	}
	// Only the entry server is offered; backends stay behind the balancer.
	lab.publish("entry")
	for _, name := range []string{"main", "backend-2", "entry"} {
		lab.deploy(name)
	}
	lab.issue()
	lab.expectNames("entry · REALITY", "entry · Plain XHTTP")
	for name, route := range lab.routes() {
		if !strings.Contains(route, "@entry.example.org:") {
			t.Fatalf("%s does not point at the entry server", name)
		}
	}
	before := lab.routes()

	// Backend failover and backend redeploys never change the entry links.
	lab.unreachable["backend-2"] = true
	lab.deploy("main")
	lab.expectNames("entry · REALITY", "entry · Plain XHTTP")
	lab.expectStableRoutes(before)

	// A backend offered as a direct connection is listed by its own domain.
	lab.publish("main")
	lab.deploy("main")
	lab.expectNames("entry · REALITY", "entry · Plain XHTTP", "main · REALITY")
	if !strings.Contains(lab.routes()["main · REALITY"], "@example.com:") {
		t.Fatal("direct backend link does not use the backend domain")
	}
	lab.expectStableRoutes(before)
}

func TestManagedSubscriptionRestoreNeverRepublishesLocalRevocations(t *testing.T) {
	for _, tc := range []struct {
		name   string
		revoke func(*model.User)
	}{
		{"disabled", func(u *model.User) { u.Enabled = false }},
		{"quota blocked", func(u *model.User) { u.QuotaBlocked = true }},
		{"expired", func(u *model.User) { past := time.Now().Add(-time.Hour).UTC(); u.ExpiryDate = &past }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lab := newSubscriptionLab(t)
			lab.configure("main", reality, plain)
			lab.addServer("second", selfSNI)
			for _, name := range []string{"main", "second"} {
				lab.publish(name)
				lab.deploy(name)
			}
			lab.issue()
			user, err := lab.app.store.GetUser(lab.app.ctx, lab.server("main").ID, "alice")
			if err != nil {
				t.Fatal(err)
			}
			tc.revoke(user)
			if err := lab.app.store.UpdateUser(lab.app.ctx, user); err != nil {
				t.Fatal(err)
			}
			lab.sync()
			lab.expectNames("second · TLS")
			// The restored runtime still has the user active; local state keeps it withdrawn.
			lab.staleRuntime["main"] = true
			lab.operate("server.restore", "main")
			lab.expectNames("second · TLS")
		})
	}
}
