package reconciler

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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
	// notFound is true when the namespace holds no rule to remove.
	notFound bool
}

func (m *removerNS) RemoveNamespaceRules(backend, nsName, _ string) (int, error) {
	m.log.add("remove." + backend + "." + nsName)
	if m.notFound {
		return 0, m.err
	}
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
	got := log.recorded()
	for _, call := range got {
		if call == "old.teardown" || strings.HasPrefix(call, "remove.iptables.") {
			t.Errorf("the failed switch ran %q, so the old rules did not stay", call)
		}
	}
	// The partial writes of the new backend are rolled back: the host table and the
	// namespace tables.
	for _, want := range []string{"new.teardown", "remove.nftables.ns-alpha"} {
		if !slices.Contains(got, want) {
			t.Errorf("calls = %v, want %q to roll back the partial write", got, want)
		}
	}
	if hasEvent(r, "access.backend_switched", "") {
		t.Error("a failed switch recorded access.backend_switched")
	}
}

func TestAFailedNamespaceWriteRemovesTheNewRulesAndKeepsTheOldRules(t *testing.T) {
	// The host write succeeds, and the write of the NAT rules of a namespace fails.
	r, ns, _, _, log := switchFixture(t, config.BackendIptables, config.BackendNftables)
	ns.pathErr = errors.New("iptables -t nat -A POSTROUTING: failed")

	err := r.SwitchBackend()
	if err == nil {
		t.Fatal("SwitchBackend returned no error for a failed namespace write")
	}
	got := log.recorded()
	if !slices.Contains(got, "new.teardown") || !slices.Contains(got, "remove.iptables.ns-alpha") {
		t.Errorf("calls = %v, want the removal of what the failed write left", got)
	}
	for _, call := range got {
		if call == "old.teardown" || call == "remove.nftables.ns-alpha" {
			t.Errorf("the failed switch ran %q, so the old rules did not stay", call)
		}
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
	r, ns, _, oldW, log := switchFixture(t, config.BackendNftables, config.BackendIptables)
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
	// The removal runs each step although the first one fails.
	got := log.recorded()
	for _, want := range []string{"new.apply", "old.teardown", "remove.iptables.ns-alpha"} {
		if !slices.Contains(got, want) {
			t.Errorf("calls = %v, want %q", got, want)
		}
	}
	// Three rules of the chains and three rules of the namespace count as removed.
	if !hasEvent(r, "access.backend_switched", "from iptables to nftables, removed 6 rules") {
		t.Errorf("the switch recorded no access.backend_switched with 6 rules: %v", r.Events())
	}
}

func TestNoSwitchRunsWhenTheHostHoldsNoRulesOfTheOtherBackend(t *testing.T) {
	// The host holds the rules of the backend of the key only.
	r, ns, _, _, log := switchFixture(t, config.BackendNftables, config.BackendNftables)
	ns.notFound = true

	if err := r.SwitchBackend(); err != nil {
		t.Fatalf("SwitchBackend: %v", err)
	}
	for _, call := range log.recorded() {
		if strings.HasSuffix(call, ".apply") || strings.HasSuffix(call, ".teardown") {
			t.Errorf("the host holds no rule of the other backend, but the switch ran %q", call)
		}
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

func TestTheSwitchRemovesLeftoverIptablesNATWhenNoChainRemains(t *testing.T) {
	// A restart on the iptables backend left the NAT rules and removed the chains.
	r, _, _, _, log := switchFixture(t, config.BackendNftables)

	if err := r.SwitchBackend(); err != nil {
		t.Fatalf("SwitchBackend: %v", err)
	}
	if !slices.Contains(log.recorded(), "remove.iptables.ns-alpha") {
		t.Errorf("calls = %v, want the removal of the iptables rules of ns-alpha", log.recorded())
	}
	if !hasEvent(r, "access.backend_switched", "from iptables to nftables, removed 3 rules") {
		t.Errorf("events = %v", r.Events())
	}
}

func TestTheSwitchRecordsNoEventWhenNoLeftoverRuleExists(t *testing.T) {
	r, ns, _, _, _ := switchFixture(t, config.BackendNftables)
	ns.notFound = true

	if err := r.SwitchBackend(); err != nil {
		t.Fatalf("SwitchBackend: %v", err)
	}
	if hasEvent(r, "access.backend_switched", "") {
		t.Errorf("a switch that removed nothing recorded an event: %v", r.Events())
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

// A Shutdown on the iptables backend leaves the namespace rules in place, so the next start
// finds them and records no access.path_repaired for a rule that it did not lose.
func TestARestartOnTheIptablesBackendRemovesNoNamespaceRule(t *testing.T) {
	log := &callLog{}
	ns := &removerNS{mockNS: newMockNS(), log: log}
	nsName := ns.GetName("corp")
	ns.namespaces[nsName] = true
	r := New(writePublishConfig(t), ns, newMockDaemon(), newMockRouting(), time.Second, nil, "10.200.0.0/16")
	r.SetChainWriter(&fakeChainWriter{})

	if err := r.Shutdown(); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	for _, call := range log.recorded() {
		if strings.HasPrefix(call, "remove.") {
			t.Errorf("Shutdown on the iptables backend ran %q", call)
		}
	}
	if err := r.Reconcile(); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if got := pathEvents(r); len(got) != 0 {
		t.Errorf("the restart recorded access.path_repaired: %+v", got)
	}
}

func TestUninstallRunsNoIptablesWriterOnAHostWithoutIptables(t *testing.T) {
	for _, backend := range []string{config.BackendIptables, config.BackendNftables} {
		r, _, _, _, log := switchFixture(t, backend)
		r.lookPath = func(name string) (string, error) {
			if name == "iptables" || name == "ip6tables" {
				return "", errors.New("not found")
			}
			return "/usr/sbin/" + name, nil
		}

		requireOnlyStateDirErrors(t, r.Uninstall())

		for _, call := range log.recorded() {
			// With the backend iptables, the writer of the daemon is an iptables writer.
			// With the backend nftables, the other-backend writer is the iptables writer.
			if backend == config.BackendIptables && call == "new.teardown" {
				t.Errorf("backend %s: Uninstall ran the iptables writer without iptables: %v", backend, log.recorded())
			}
			if backend == config.BackendNftables && call == "old.teardown" {
				t.Errorf("backend %s: Uninstall ran the iptables writer without iptables: %v", backend, log.recorded())
			}
			if strings.HasPrefix(call, "remove.iptables.") {
				t.Errorf("backend %s: Uninstall removed iptables rules without iptables: %v", backend, log.recorded())
			}
		}
	}
}

func TestAReloadWithAChangedFirewallBackendKeepsTheBackendAndRecordsOneEvent(t *testing.T) {
	cfgPath := writeAccessConfig(t, "", "alpha")
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, append(data, []byte("firewall_backend: nftables\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	r := New(cfgPath, newMockNS(), newMockDaemon(), newMockRouting(), time.Second, nil, "10.200.0.0/16")

	r.CheckBackendReload()

	if got := r.FirewallBackend(); got != config.BackendIptables {
		t.Errorf("the backend is %q after the reload, want iptables", got)
	}
	count := 0
	for _, e := range r.Events() {
		if e.Type == "access.backend_reload_ignored" {
			count++
			if !strings.Contains(e.Message, "a restart applies the change") {
				t.Errorf("the message %q does not say that a restart applies the change", e.Message)
			}
		}
	}
	if count != 1 {
		t.Errorf("recorded %d access.backend_reload_ignored events, want 1: %v", count, r.Events())
	}
}

func TestAReloadWithTheSameFirewallBackendRecordsNoEvent(t *testing.T) {
	r := New(writeAccessConfig(t, "", "alpha"), newMockNS(), newMockDaemon(), newMockRouting(), time.Second, nil, "10.200.0.0/16")
	r.CheckBackendReload()
	if hasEvent(r, "access.backend_reload_ignored", "") {
		t.Errorf("events = %v", r.Events())
	}
}

// useStateFile points r at a state file in a temporary directory. content "" leaves the
// file absent. The test never touches /var/lib/hydrascale.
func useStateFile(t *testing.T, r *Reconciler, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "firewall-backend")
	if content != "" {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r.SetBackendStatePath(path)
	return path
}

func readState(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func countCalls(log *callLog, prefix string) int {
	n := 0
	for _, call := range log.recorded() {
		if strings.HasPrefix(call, prefix) {
			n++
		}
	}
	return n
}

func TestASecondNftablesStartRunsNoIptablesRemoval(t *testing.T) {
	r, _, _, _, log := switchFixture(t, config.BackendNftables)
	useStateFile(t, r, "nftables\n")

	if err := r.SwitchBackend(); err != nil {
		t.Fatalf("SwitchBackend: %v", err)
	}
	if got := log.recorded(); len(got) != 0 {
		t.Errorf("calls = %v, want none for a state file at nftables", got)
	}
}

func TestAnAbsentStateFileRunsTheIptablesRemovalOnceAndWritesTheFile(t *testing.T) {
	r, _, _, _, log := switchFixture(t, config.BackendNftables)
	path := useStateFile(t, r, "")

	for i := 0; i < 2; i++ {
		if err := r.SwitchBackend(); err != nil {
			t.Fatalf("SwitchBackend: %v", err)
		}
	}
	if got := countCalls(log, "remove.iptables."); got != 1 {
		t.Errorf("the removal ran %d times, want once: %v", got, log.recorded())
	}
	if got := readState(t, path); got != config.BackendNftables {
		t.Errorf("the state file holds %q, want nftables", got)
	}
}

func TestAStateFileAtIptablesRunsTheIptablesRemoval(t *testing.T) {
	r, _, _, _, log := switchFixture(t, config.BackendNftables)
	path := useStateFile(t, r, "iptables\n")

	if err := r.SwitchBackend(); err != nil {
		t.Fatalf("SwitchBackend: %v", err)
	}
	if got := countCalls(log, "remove.iptables."); got != 1 {
		t.Errorf("the removal ran %d times, want once", got)
	}
	if got := readState(t, path); got != config.BackendNftables {
		t.Errorf("the state file holds %q, want nftables", got)
	}
}

func TestAFailedReadOfTheLiveRulesRunsNoRemovalAndRecordsNoBackend(t *testing.T) {
	r, _, _, _, log := switchFixture(t, config.BackendNftables)
	path := useStateFile(t, r, "")
	r.SetRunner(&scriptedRunner{results: map[string]execx.Result{
		iptablesProbe: {Output: []byte("iptables: Resource temporarily unavailable"), Err: errors.New("exit status 4")},
		nftProbe:      {Output: []byte(noTable), Err: errors.New("exit status 1")},
	}})

	if err := r.SwitchBackend(); err != nil {
		t.Fatalf("SwitchBackend: %v", err)
	}
	if got := log.recorded(); len(got) != 0 {
		t.Errorf("calls = %v, want no removal after a failed read", got)
	}
	if !hasEvent(r, "teardown.failed", "read the backend of the live rules") {
		t.Errorf("events = %v, want teardown.failed for the read", r.Events())
	}
	if got := readState(t, path); got != "" {
		t.Errorf("the state file holds %q, want it absent", got)
	}
}

func TestAFailedLeftoverRemovalKeepsTheStateFileSoTheNextStartTriesAgain(t *testing.T) {
	r, ns, _, _, _ := switchFixture(t, config.BackendNftables)
	path := useStateFile(t, r, "iptables\n")
	ns.err = errors.New("iptables: Resource temporarily unavailable")

	if err := r.SwitchBackend(); err != nil {
		t.Fatalf("SwitchBackend: %v", err)
	}
	if got := readState(t, path); got != config.BackendIptables {
		t.Errorf("the state file holds %q, want iptables", got)
	}
}

func TestAnIptablesStartWritesIptablesToTheStateFile(t *testing.T) {
	r, _, _, _, _ := switchFixture(t, config.BackendIptables)
	path := useStateFile(t, r, "nftables\n")

	if err := r.SwitchBackend(); err != nil {
		t.Fatalf("SwitchBackend: %v", err)
	}
	if got := readState(t, path); got != config.BackendIptables {
		t.Errorf("the state file holds %q, want iptables", got)
	}
}

func TestAFailedWriteLeavesTheStateFileAtTheOldBackend(t *testing.T) {
	r, _, newW, _, _ := switchFixture(t, config.BackendNftables, config.BackendIptables)
	path := useStateFile(t, r, "iptables\n")
	newW.applyErr = errors.New("nft -f - failed")

	if err := r.SwitchBackend(); err == nil {
		t.Fatal("SwitchBackend returned no error")
	}
	if got := readState(t, path); got != config.BackendIptables {
		t.Errorf("the state file holds %q, want iptables", got)
	}
}
