package reconciler

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"hydrascale/internal/config"
	"hydrascale/internal/daemon"
	"hydrascale/internal/execx"
	"hydrascale/internal/hostaccess"
)

// writeHostAccessConfig writes a configuration file that holds one tailnet, with the
// host_access value that the caller gives.
func writeHostAccessConfig(t *testing.T, id string, hostAccess bool) string {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")

	cfg := config.DefaultConfig()
	cfg.SecretsFile = filepath.Join(filepath.Dir(cfgPath), "secrets.yaml")
	cfg.Tailnets = append(cfg.Tailnets, config.Tailnet{ID: id, HostAccess: &hostAccess})
	if err := config.SaveConfig(cfgPath, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	return cfgPath
}

// liveState returns an actual state that holds one healthy tailnet.
func liveState(id string) map[string]*TailnetState {
	return map[string]*TailnetState{
		id: {ID: id, NsName: "ns-" + id, NsExists: true, DaemonHealthy: true},
	}
}

func TestDiffEmitsAHostAccessTeardownWhenHostAccessIsFalse(t *testing.T) {
	cfgPath := writeHostAccessConfig(t, "corp", false)
	r := newTestReconciler(cfgPath, newMockNS(), newMockDaemon(), newMockRouting())

	desired, _ := r.DesiredState()
	actions := r.Diff(desired, liveState("corp"))

	if countActions(actions)[ActionTeardownHostAccess] != 1 {
		t.Errorf("teardown_host_access = %d, want 1", countActions(actions)[ActionTeardownHostAccess])
	}
}

func TestDiffEmitsNoHostAccessTeardownWhenHostAccessIsTrue(t *testing.T) {
	cfgPath := writeHostAccessConfig(t, "corp", true)
	r := newTestReconciler(cfgPath, newMockNS(), newMockDaemon(), newMockRouting())

	desired, _ := r.DesiredState()
	actions := r.Diff(desired, liveState("corp"))

	counts := countActions(actions)
	if counts[ActionTeardownHostAccess] != 0 {
		t.Errorf("teardown_host_access = %d, want 0", counts[ActionTeardownHostAccess])
	}
	if counts[ActionSyncHostAccess] != 1 {
		t.Errorf("sync_host_access = %d, want 1", counts[ActionSyncHostAccess])
	}
}

func TestDiffEmitsOneHostAccessTeardownForOneTailnet(t *testing.T) {
	cfgPath := writeHostAccessConfig(t, "corp", false)
	r := newTestReconciler(cfgPath, newMockNS(), newMockDaemon(), newMockRouting())

	var got []string
	r.teardownHostAccess = func(nsName string, index int, infraSubnet string) error {
		got = append(got, nsName)
		return nil
	}

	desired, _ := r.DesiredState()
	for range 3 {
		r.Apply(r.Diff(desired, liveState("corp")))
	}

	if len(got) != 1 {
		t.Errorf("the reconciler tore down host access %d times, want 1: %v", len(got), got)
	}
}

func TestApplyRecordsTeardownFailedWhenTheHostAccessTeardownFails(t *testing.T) {
	cfgPath := writeHostAccessConfig(t, "corp", false)
	r := newTestReconciler(cfgPath, newMockNS(), newMockDaemon(), newMockRouting())
	r.teardownHostAccess = func(nsName string, index int, infraSubnet string) error {
		return errors.New("iptables: Permission denied")
	}

	desired, _ := r.DesiredState()
	r.Apply(r.Diff(desired, liveState("corp")))

	if !hasEvent(r, "teardown.failed", "iptables: Permission denied") {
		t.Errorf("the event list holds no teardown.failed: %v", r.Events())
	}
}

func TestApplyRecordsTeardownFailedWhenTheNamespaceDeleteFails(t *testing.T) {
	cfgPath := writeTestConfig(t)
	ns := newMockNS()
	ns.deleteErr = errors.New("ip netns del: device busy")
	r := newTestReconciler(cfgPath, ns, newMockDaemon(), newMockRouting())

	r.Apply([]Action{{Type: ActionDeleteNS, TailnetID: "corp", NsName: "ns-corp"}})

	if !hasEvent(r, "teardown.failed", "device busy") {
		t.Errorf("the event list holds no teardown.failed: %v", r.Events())
	}
}

func TestDeleteNamespaceRemovesTheNamesOfTheTailnetFromTheHostsFile(t *testing.T) {
	dir := t.TempDir()
	hostsPath := filepath.Join(dir, "hosts")
	ha := hostaccess.NewManager("hosts", hostsPath, "10.200.0.0/16", 0)
	ha.Sync("corp", statusWithPeer("corp.ts.net", "laptop", "100.64.0.1"), "10.200.0.2", "vh001", "10.200.0.1", "ns-corp")
	ha.Sync("home", statusWithPeer("home.ts.net", "server", "100.64.1.1"), "10.200.0.6", "vh002", "10.200.0.5", "ns-home")

	cfgPath := writeTestConfig(t, "home")
	r := New(cfgPath, newMockNS(), newMockDaemon(), newMockRouting(), time.Second, ha, "10.200.0.0/16")

	// The state directory removal belongs to root, so the result of executeAction depends
	// on the user that runs the test. The hosts file is the observable result here.
	_ = r.executeAction(Action{Type: ActionDeleteNS, TailnetID: "corp", NsName: "ns-corp"})

	after, err := os.ReadFile(hostsPath)
	if err != nil {
		t.Fatalf("read the hosts file: %v", err)
	}
	if strings.Contains(string(after), "corp-laptop") {
		t.Errorf("the hosts file still holds a name of the removed tailnet:\n%s", after)
	}
}

// hostAccessTeardownFixture returns a reconciler whose host access manager holds the
// tailnets corp and home, and a Recorder that answers the route commands of a teardown.
// The host route table holds one peer route on the veth device of each tailnet, so the
// Recorder fails the test when the teardown removes a route of home.
func hostAccessTeardownFixture(t *testing.T) (*Reconciler, *execx.Recorder, string) {
	t.Helper()
	hostsPath := filepath.Join(t.TempDir(), "hosts")
	ha := hostaccess.NewManager("hosts", hostsPath, "10.200.0.0/16", 0)
	ha.Runner = silentRunner{}
	ha.Sync("corp", statusWithPeer("corp.ts.net", "laptop", "100.64.0.1"), "10.200.0.2", "vh001", "10.200.0.1", "ns-corp")
	ha.Sync("home", statusWithPeer("home.ts.net", "server", "100.64.1.1"), "10.200.0.6", "vh002", "10.200.0.5", "ns-home")

	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte(
		"100.64.0.1 via 10.200.0.1 dev vh001\n100.64.1.1 via 10.200.0.5 dev vh002\n")},
		"ip", "route", "show")
	rec.Script(execx.Result{}, "ip", "-6", "route", "show")
	rec.Script(execx.Result{}, "ip", "route", "del", "100.64.0.1")
	ha.Runner = rec

	cfgPath := writeHostAccessConfig(t, "corp", false)
	r := New(cfgPath, newMockNS(), newMockDaemon(), newMockRouting(), time.Second, ha, "10.200.0.0/16")
	return r, rec, hostsPath
}

// routeDeletes returns the destination of each `ip route del` command that rec recorded.
func routeDeletes(rec *execx.Recorder) []string {
	var dests []string
	for _, c := range rec.Calls() {
		if c.Name == "ip" && len(c.Args) == 3 && c.Args[0] == "route" && c.Args[1] == "del" {
			dests = append(dests, c.Args[2])
		}
	}
	return dests
}

func TestHostAccessTeardownRemovesTheHostRoutesAndNamesOfThatTailnetOnly(t *testing.T) {
	r, rec, hostsPath := hostAccessTeardownFixture(t)
	r.teardownHostAccess = func(nsName string, index int, infraSubnet string) error { return nil }

	if err := r.executeAction(Action{Type: ActionTeardownHostAccess, TailnetID: "corp"}); err != nil {
		t.Fatalf("executeAction: %v", err)
	}

	if got := routeDeletes(rec); !slices.Equal(got, []string{"100.64.0.1"}) {
		t.Errorf("route removals = %v, want [100.64.0.1]", got)
	}
	hosts, err := os.ReadFile(hostsPath)
	if err != nil {
		t.Fatalf("read the hosts file: %v", err)
	}
	if strings.Contains(string(hosts), "corp-laptop") {
		t.Errorf("the hosts file still holds a name of corp:\n%s", hosts)
	}
	if !strings.Contains(string(hosts), "home-server") {
		t.Errorf("the hosts file lost a name of home:\n%s", hosts)
	}
}

func TestHostAccessTeardownRemovesTheHostRoutesWhenTheRuleRemovalFails(t *testing.T) {
	r, rec, _ := hostAccessTeardownFixture(t)
	r.teardownHostAccess = func(nsName string, index int, infraSubnet string) error {
		return errors.New("iptables: Permission denied")
	}
	rec.Script(execx.Result{Err: errors.New("RTNETLINK answers: Operation not permitted")},
		"ip", "route", "del", "100.64.0.1")

	err := r.executeAction(Action{Type: ActionTeardownHostAccess, TailnetID: "corp"})

	if got := routeDeletes(rec); !slices.Equal(got, []string{"100.64.0.1"}) {
		t.Errorf("route removals = %v, want [100.64.0.1]", got)
	}
	for _, want := range []string{"iptables: Permission denied", "Operation not permitted"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("executeAction error = %v, want it to name %q", err, want)
		}
		if !hasEvent(r, "teardown.failed", want) {
			t.Errorf("no teardown.failed names %q: %v", want, r.Events())
		}
	}
}

func TestLoopRecordsRulesReapedAtStart(t *testing.T) {
	cfgPath := writeTestConfig(t)
	ns := newMockNS()
	ns.reapCount = 2
	r := newTestReconciler(cfgPath, ns, newMockDaemon(), newMockRouting())

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.Loop(ctx); err != nil {
		t.Fatalf("Loop: %v", err)
	}

	if !hasEvent(r, "rules.reaped", "2") {
		t.Errorf("the event list holds no rules.reaped: %v", r.Events())
	}
}

// hasEvent reports whether the event list holds one event of the type eventType whose
// message contains substring.
func hasEvent(r *Reconciler, eventType, substring string) bool {
	for _, e := range r.Events() {
		if e.Type == eventType && strings.Contains(e.Message, substring) {
			return true
		}
	}
	return false
}

// statusWithPeer returns a status that holds one peer with one IPv4 address.
func statusWithPeer(suffix, hostname, ip string) *daemon.TailscaleStatus {
	return &daemon.TailscaleStatus{
		MagicDNSSuffix: suffix,
		Peer: map[string]daemon.StatusNode{
			"key": {HostName: hostname, TailscaleIPs: []string{ip}, Online: true},
		},
	}
}
