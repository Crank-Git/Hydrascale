package reconciler

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"hydrascale/internal/access"
	"hydrascale/internal/config"
	"hydrascale/internal/execx"
)

// scriptedRunner answers each command with the result that the test set for its line. A
// command with no entry fails, as a program that the host does not run.
type scriptedRunner struct {
	mu      sync.Mutex
	results map[string]execx.Result
}

func (s *scriptedRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	s.mu.Lock()
	defer s.mu.Unlock()
	res, ok := s.results[line]
	if !ok {
		return nil, errors.New("unscripted command: " + line)
	}
	return res.Output, res.Err
}

const (
	iptablesProbe = "iptables -S HYDRASCALE-FWD"
	nftProbe      = "nft -j list table inet hydrascale"
	noChain       = "iptables: No chain/target/match by that name.\n"
	noTable       = "Error: No such file or directory\n"
	nftTwoRules   = `{"nftables":[{"table":{"family":"inet","name":"hydrascale"}},` +
		`{"rule":{"family":"inet","table":"hydrascale","chain":"forward","expr":[]}},` +
		`{"rule":{"family":"inet","table":"hydrascale","chain":"input","expr":[]}}]}`
)

// logWriter is a ChainWriter that records its calls in a shared log.
type logWriter struct {
	name        string
	log         *callLog
	applyErr    error
	teardownErr error
}

func (w *logWriter) Apply(context.Context, access.Compiled) (access.Result, error) {
	w.log.add(w.name + ".apply")
	return access.Result{Wrote: true}, w.applyErr
}

func (w *logWriter) Teardown(context.Context) error {
	w.log.add(w.name + ".teardown")
	return w.teardownErr
}

func (w *logWriter) Check(context.Context, access.Compiled) ([]string, error) { return nil, nil }

// removerNS is a namespace manager double that records the rule removals.
type removerNS struct {
	*mockNS
	log *callLog
	err error
}

func (m *removerNS) RemoveNamespaceRules(backend, nsName, _ string) (int, error) {
	m.log.add("remove." + backend + "." + nsName)
	return 3, m.err
}

// switchFixture returns a Reconciler that runs backend, with one namespace for alpha. The
// host holds the rules of the backends in held. The writer of the new backend and the
// writer of the old backend share one log.
func switchFixture(t *testing.T, backend string, held ...string) (*Reconciler, *removerNS, *logWriter, *logWriter, *callLog) {
	t.Helper()
	log := &callLog{}
	ns := &removerNS{mockNS: newMockNS(), log: log}
	ns.namespaces[ns.GetName("alpha")] = true
	r := New(writeAccessConfig(t, "", "alpha"), ns, newMockDaemon(), newMockRouting(), time.Second, nil, "10.200.0.0/16",
		WithFirewallBackend(backend))

	newW := &logWriter{name: "new", log: log}
	oldW := &logWriter{name: "old", log: log}
	r.SetChainWriter(newW)
	r.SetBackendWriters(func(string) []ChainWriter { return []ChainWriter{oldW} })

	results := map[string]execx.Result{
		iptablesProbe:  {Output: []byte(noChain), Err: errors.New("exit status 1")},
		nftProbe:       {Output: []byte(noTable), Err: errors.New("exit status 1")},
		"iptables -S":  {Output: []byte("-A HYDRASCALE-FWD -j RETURN\n-A FORWARD -j HYDRASCALE-FWD\n-A INPUT -j HYDRASCALE-OUT\n")},
		"ip6tables -S": {},
	}
	if slices.Contains(held, config.BackendIptables) {
		results[iptablesProbe] = execx.Result{Output: []byte("-N HYDRASCALE-FWD\n")}
	}
	if slices.Contains(held, config.BackendNftables) {
		results[nftProbe] = execx.Result{Output: []byte(nftTwoRules)}
	}
	r.SetRunner(&scriptedRunner{results: results})
	r.lookPath = func(string) (string, error) { return "/usr/sbin/x", nil }
	return r, ns, newW, oldW, log
}

func TestTheSwitchFromIptablesToNftablesWritesFirstAndRemovesSecond(t *testing.T) {
	r, _, _, _, log := switchFixture(t, config.BackendNftables, config.BackendIptables)

	if err := r.SwitchBackend(); err != nil {
		t.Fatalf("SwitchBackend: %v", err)
	}

	got := log.recorded()
	write, teardown, remove := indexOf(got, "new.apply"), indexOf(got, "old.teardown"), indexOf(got, "remove.iptables.ns-alpha")
	if write < 0 || teardown < 0 || remove < 0 || write > teardown || write > remove {
		t.Fatalf("calls = %v, want the write of the new rules before the removal of the old rules", got)
	}
	if !hasEvent(r, "access.backend_switched", "from iptables to nftables, removed 6 rules") {
		t.Errorf("the event list holds no access.backend_switched with 3 namespace rules and 2 chain rules: %v", r.Events())
	}
}

func TestTheSwitchFromNftablesToIptablesRemovesTheTableAndTheNamespaceTables(t *testing.T) {
	r, _, _, _, log := switchFixture(t, config.BackendIptables, config.BackendNftables)

	if err := r.SwitchBackend(); err != nil {
		t.Fatalf("SwitchBackend: %v", err)
	}

	got := log.recorded()
	if indexOf(got, "new.apply") > indexOf(got, "old.teardown") || indexOf(got, "remove.nftables.ns-alpha") < 0 {
		t.Fatalf("calls = %v, want the write before the removal, and the removal of the namespace table", got)
	}
	// The table of the host held two rules, and the namespace removal reports three.
	if !hasEvent(r, "access.backend_switched", "from nftables to iptables, removed 5 rules") {
		t.Errorf("events = %v", r.Events())
	}
}

func TestAFailedWriteKeepsTheOldRulesAndStopsTheDaemon(t *testing.T) {
	r, _, newW, _, log := switchFixture(t, config.BackendNftables, config.BackendIptables)
	newW.applyErr = errors.New("nft -f - failed: Operation not supported")

	err := r.SwitchBackend()
	if err == nil {
		t.Fatal("SwitchBackend returned no error for a failed write")
	}
	for _, want := range []string{"from iptables to nftables", "Operation not supported", "iptables rules stay in place"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error %q does not hold %q", err, want)
		}
	}
	for _, call := range log.recorded() {
		if strings.Contains(call, "teardown") || strings.HasPrefix(call, "remove.") {
			t.Errorf("the failed switch ran %q, so the old rules did not stay", call)
		}
	}
	if hasEvent(r, "access.backend_switched", "") {
		t.Error("a failed switch recorded access.backend_switched")
	}
}

func TestTheLoopReturnsTheErrorOfAFailedSwitch(t *testing.T) {
	r, _, newW, _, _ := switchFixture(t, config.BackendNftables, config.BackendIptables)
	newW.applyErr = errors.New("write refused")

	if err := r.Loop(context.Background()); err == nil || !strings.Contains(err.Error(), "write refused") {
		t.Fatalf("Loop = %v, want the error of the write", err)
	}
}

func TestTheRemovalCollectsItsFailuresAndTheSwitchStillSucceeds(t *testing.T) {
	r, ns, _, oldW, _ := switchFixture(t, config.BackendNftables, config.BackendIptables)
	oldW.teardownErr = errors.New("iptables -X HYDRASCALE-FWD: chain in use")
	ns.err = errors.New("ip netns exec: no such namespace")

	if err := r.SwitchBackend(); err != nil {
		t.Fatalf("SwitchBackend: %v", err)
	}
	for _, want := range []string{"chain in use", "no such namespace"} {
		if !hasEvent(r, "teardown.failed", want) {
			t.Errorf("no teardown.failed holds %q: %v", want, r.Events())
		}
	}
	if !hasEvent(r, "access.backend_switched", "from iptables to nftables") {
		t.Errorf("the switch recorded no access.backend_switched: %v", r.Events())
	}
}

func TestNoSwitchRunsWhenTheHostHoldsNoRulesOfTheOtherBackend(t *testing.T) {
	// The host holds the rules of the backend of the key only.
	r, _, _, _, log := switchFixture(t, config.BackendNftables, config.BackendNftables)

	if err := r.SwitchBackend(); err != nil {
		t.Fatalf("SwitchBackend: %v", err)
	}
	if got := log.recorded(); len(got) != 0 {
		t.Errorf("calls = %v, want none", got)
	}
	if hasEvent(r, "access.backend_switched", "") {
		t.Error("the event list holds access.backend_switched")
	}
}

func TestNoSwitchRunsOnAHostThatHoldsNoProgramOfTheOtherBackend(t *testing.T) {
	r, _, _, _, log := switchFixture(t, config.BackendNftables, config.BackendIptables)
	r.lookPath = func(name string) (string, error) {
		if name == "iptables" {
			return "", errors.New("not found")
		}
		return "/usr/sbin/" + name, nil
	}

	if err := r.SwitchBackend(); err != nil {
		t.Fatalf("SwitchBackend: %v", err)
	}
	if got := log.recorded(); len(got) != 0 {
		t.Errorf("calls = %v, want none", got)
	}
}

func TestUninstallRemovesTheRulesOfBothBackends(t *testing.T) {
	r, _, _, _, log := switchFixture(t, config.BackendIptables)

	requireOnlyStateDirErrors(t, r.Uninstall())

	got := log.recorded()
	for _, want := range []string{"new.teardown", "old.teardown", "remove.nftables.ns-alpha"} {
		if !slices.Contains(got, want) {
			t.Errorf("Uninstall did not run %q: %v", want, got)
		}
	}
}

func TestShutdownRemovesTheNamespaceRulesOfTheRunningBackend(t *testing.T) {
	r, _, _, _, log := switchFixture(t, config.BackendNftables)

	if err := r.Shutdown(); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	got := log.recorded()
	if !slices.Contains(got, "new.teardown") || !slices.Contains(got, "remove.nftables.ns-alpha") {
		t.Errorf("Shutdown ran %v, want the table of the host and the table of the namespace removed", got)
	}
	if slices.Contains(got, "old.teardown") {
		t.Errorf("Shutdown removed the rules of the other backend: %v", got)
	}
}

// A Shutdown removes the namespace rules of the running backend on every stop, so the next
// start on the iptables backend must write each of them again.
func TestARestartOnTheIptablesBackendWritesTheNamespaceRulesAgain(t *testing.T) {
	log := &callLog{}
	ns := &removerNS{mockNS: newMockNS(), log: log}
	nsName := ns.GetName("corp")
	ns.namespaces[nsName] = true
	dm := newMockDaemon()
	dm.healthy["corp"] = true
	dm.statusResult = statusWithPeer("corp.ts.net", "peer", "100.64.0.2")
	r := New(writePublishConfig(t), ns, dm, newMockRouting(), time.Second, newHostAccessManager(t), "10.200.0.0/16")
	r.SetChainWriter(&fakeChainWriter{})
	var setups []publishCall
	r.setupHostAccess = func(name string, _ int, _ string, publish []string, ipv6 bool) error {
		setups = append(setups, publishCall{nsName: name, publish: publish, ipv6: ipv6})
		return nil
	}

	if err := r.Shutdown(); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if !slices.Contains(log.recorded(), "remove.iptables."+nsName) {
		t.Fatalf("Shutdown removed no iptables rule of %s: %v", nsName, log.recorded())
	}

	if err := r.Reconcile(); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if !slices.Contains(ns.pathNames, nsName) {
		t.Errorf("the first tick wrote no host NAT for %s: %v", nsName, ns.pathNames)
	}
	// The host access setup waits for a healthy tailscaled, which the first tick starts.
	if err := r.Reconcile(); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	// The host NAT and the listen DNAT come from EnsureForwardPath. The namespace NAT, the
	// DNS DNAT and the published ports come from the host access setup.
	if !slices.Contains(ns.pathNames, nsName) {
		t.Errorf("the first tick wrote no host NAT for %s: %v", nsName, ns.pathNames)
	}
	if len(setups) != 1 || setups[0].nsName != nsName || !slices.Equal(setups[0].publish, []string{"tcp/22"}) {
		t.Errorf("the second tick wrote the namespace rules %+v, want one setup of %s with tcp/22", setups, nsName)
	}
}
