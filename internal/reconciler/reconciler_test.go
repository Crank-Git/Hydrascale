package reconciler

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"hydrascale/internal/config"
	"hydrascale/internal/daemon"
	"hydrascale/internal/namespaces"
	"hydrascale/internal/routing"
)

func TestSafeStateDir(t *testing.T) {
	valid := map[string]string{
		"corp-prod": filepath.Join(daemon.DefaultStateDir, "corp-prod"),
		"personal":  filepath.Join(daemon.DefaultStateDir, "personal"),
		"a.b_c-1":   filepath.Join(daemon.DefaultStateDir, "a.b_c-1"),
	}
	for id, want := range valid {
		got, ok := safeStateDir(id)
		if !ok || got != want {
			t.Errorf("safeStateDir(%q) = %q,%v; want %q,true", id, got, ok, want)
		}
	}
	// Path-traversal and otherwise-invalid ids must be rejected (never RemoveAll'd).
	for _, bad := range []string{"", "..", "../etc", "a/b", "foo/../..", ".", "/", "../../root"} {
		if got, ok := safeStateDir(bad); ok {
			t.Errorf("safeStateDir(%q) = %q,true; want rejected", bad, got)
		}
	}
}

// --- Mock implementations ---

type mockNS struct {
	namespaces map[string]bool // nsName -> exists
	createErr  error
	deleteErr  error
	listErr    error
	reapCount  int    // the count that ReapStaleRules returns
	reapErr    error  // the error that ReapStaleRules returns
	legacy     int    // the count that RemoveLegacyForwardRules returns
	forwarding string // the value that NamespaceForwarding returns

	pathNames      []string // the namespace of each EnsureForwardPath call, in order
	pathWritten    []string // the rules that EnsureForwardPath returns
	pathErr        error    // the error that EnsureForwardPath returns
	hostFwdCalls   int      // the count of EnsureHostForwarding calls
	hostFwdChanged bool     // the change that EnsureHostForwarding reports
	hostFwdErr     error    // the error that EnsureHostForwarding returns
}

func newMockNS() *mockNS {
	return &mockNS{namespaces: make(map[string]bool)}
}

func (m *mockNS) Create(tailnetID string, infraSubnet string) error {
	if m.createErr != nil {
		return m.createErr
	}
	m.namespaces[m.GetName(tailnetID)] = true
	return nil
}

func (m *mockNS) Delete(nsName string, infraSubnet string) error {
	if m.deleteErr != nil {
		return m.deleteErr
	}
	delete(m.namespaces, nsName)
	return nil
}

func (m *mockNS) List() ([]string, error) {
	if m.listErr != nil {
		return nil, m.listErr
	}
	var result []string
	for ns := range m.namespaces {
		result = append(result, ns)
	}
	return result, nil
}

func (m *mockNS) GetName(tailnetID string) string {
	return namespaces.GetNamespaceName(tailnetID)
}

func (m *mockNS) GetTailnetID(nsName string) string {
	return namespaces.GetTailnetFromNamespace(nsName)
}

func (m *mockNS) SetupVeth(nsName string, index int, infraSubnet string) error {
	return nil
}

func (m *mockNS) TeardownVeth(nsName string, infraSubnet string) error {
	return nil
}

func (m *mockNS) ReapStaleRules() (int, error) {
	return m.reapCount, m.reapErr
}

func (m *mockNS) RemoveLegacyForwardRules() (int, error) {
	return m.legacy, nil
}

func (m *mockNS) EnsureForwardPath(nsName string, index int, infraSubnet string) ([]string, error) {
	m.pathNames = append(m.pathNames, nsName)
	return m.pathWritten, m.pathErr
}

func (m *mockNS) EnsureHostForwarding() (bool, error) {
	m.hostFwdCalls++
	return m.hostFwdChanged, m.hostFwdErr
}

func (m *mockNS) NamespaceForwarding(nsName string) (string, error) {
	if m.forwarding == "" {
		return "0", nil
	}
	return m.forwarding, nil
}

type mockDaemon struct {
	mu           sync.Mutex
	healthy      map[string]bool   // tailnetID -> healthy
	backendState map[string]string // tailnetID -> BackendState that CheckHealth returns; wins over healthy
	startErr     map[string]error
	stopErr      error
	healthErr    error
	statusResult *daemon.TailscaleStatus // returned by GetStatus; nil = daemon starting
	statusErr    error                   // returned by GetStatus; non-nil = error
	unprotected  map[string]daemon.UnprotectedRecord
	allowedStart map[string]bool // tailnetID -> the allowUnprotected value of the last Start

	refreshReady map[string]bool  // tailnetID -> tailscaled is in the Running state
	refreshErr   map[string]error // tailnetID -> the error that the refresh returns
	refreshCalls []string         // the tailnet of each refresh call, in order

	splitRoutes map[string][]string // tailnetID -> split DNS domains
	splitErr    error               // returned by GetSplitDNSRoutes; non-nil = error

	// log records the order of the calls of a test that observes two doubles.
	log *callLog
}

func newMockDaemon() *mockDaemon {
	return &mockDaemon{
		healthy:      make(map[string]bool),
		startErr:     make(map[string]error),
		unprotected:  make(map[string]daemon.UnprotectedRecord),
		allowedStart: make(map[string]bool),
		refreshReady: make(map[string]bool),
		refreshErr:   make(map[string]error),
		splitRoutes:  make(map[string][]string),
	}
}

// callLog records the name of each call that a test observes, in order. Two doubles share
// one log, therefore a test reads the order of the calls across both.
type callLog struct {
	mu    sync.Mutex
	names []string
}

func (l *callLog) add(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.names = append(l.names, name)
}

func (l *callLog) recorded() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.names...)
}

// indexOf returns the position of the name in the log, and -1 for a name that the log does
// not hold.
func indexOf(names []string, name string) int {
	for i, got := range names {
		if got == name {
			return i
		}
	}
	return -1
}

func (m *mockDaemon) Start(tailnetID, nsName string, allowUnprotected bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.log != nil {
		m.log.add("start_daemon:" + tailnetID)
	}
	m.allowedStart[tailnetID] = allowUnprotected
	if err, ok := m.startErr[tailnetID]; ok && err != nil {
		return err
	}
	m.healthy[tailnetID] = true
	return nil
}

func (m *mockDaemon) UnprotectedDNS(tailnetID string) (daemon.UnprotectedRecord, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.unprotected[tailnetID]
	return rec, ok
}

func (m *mockDaemon) Stop(nsName, tailnetID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopErr != nil {
		return m.stopErr
	}
	delete(m.healthy, tailnetID)
	return nil
}

func (m *mockDaemon) CheckHealth(nsName, tailnetID string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.healthErr != nil {
		return "", m.healthErr
	}
	if state, ok := m.backendState[tailnetID]; ok {
		return state, nil
	}
	if !m.healthy[tailnetID] {
		return "", errors.New("tailscaled does not answer")
	}
	return "Running", nil
}

func (m *mockDaemon) GetSocketPath(tailnetID string) string {
	return "/tmp/test-" + tailnetID + ".sock"
}

func (m *mockDaemon) AuthorizeDaemon(tailnetID, nsName, authKey, controlURL string) error {
	return nil
}

// RefreshDNSConfigIfReady reports a refresh for a tailnet that refreshReady names, and it
// reports no refresh for every other tailnet. A tailnet with no entry stands for a
// tailscaled that is not in the Running state.
func (m *mockDaemon) RefreshDNSConfigIfReady(tailnetID, nsName string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refreshCalls = append(m.refreshCalls, tailnetID)
	if err, ok := m.refreshErr[tailnetID]; ok && err != nil {
		return false, err
	}
	return m.refreshReady[tailnetID], nil
}

// refreshed returns the tailnets whose DNS refresh the reconciler asked for, in order.
func (m *mockDaemon) refreshed() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.refreshCalls...)
}

func (m *mockDaemon) GetStatus(ctx context.Context, nsName, tailnetID string) (*daemon.TailscaleStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.statusResult, m.statusErr
}

func (m *mockDaemon) GetSplitDNSRoutes(ctx context.Context, nsName, tailnetID string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.splitErr != nil {
		return nil, m.splitErr
	}
	return m.splitRoutes[tailnetID], nil
}

type mockRouting struct {
	routes   map[string][]routing.Route
	pollErr  error
	syncErr  error
	listErr  error
	listResp []string
}

func newMockRouting() *mockRouting {
	return &mockRouting{routes: make(map[string][]routing.Route)}
}

func (m *mockRouting) PollStatus(nsName, socketPath string) ([]routing.Route, error) {
	if m.pollErr != nil {
		return nil, m.pollErr
	}
	return m.routes[nsName], nil
}

func (m *mockRouting) SyncRoutes(nsName string, routes []routing.Route, infraSubnet string) error {
	if m.syncErr != nil {
		return m.syncErr
	}
	m.routes[nsName] = routes
	return nil
}

func (m *mockRouting) ListRoutes(nsName string, infraSubnet string) ([]string, error) {
	if m.listErr != nil {
		return nil, m.listErr
	}
	return m.listResp, nil
}

// --- Helper ---

func writeTestConfig(t *testing.T, tailnets ...string) string {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")

	cfg := config.DefaultConfig()
	cfg.SecretsFile = filepath.Join(filepath.Dir(cfgPath), "secrets.yaml")
	for _, id := range tailnets {
		cfg.Tailnets = append(cfg.Tailnets, config.Tailnet{ID: id})
	}
	if err := config.SaveConfig(cfgPath, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	return cfgPath
}

func newTestReconciler(cfgPath string, ns *mockNS, dm *mockDaemon, rt *mockRouting) *Reconciler {
	return New(cfgPath, ns, dm, rt, 1*time.Second, nil, "10.200.0.0/16")
}

// --- Tests ---

func TestDesiredState(t *testing.T) {
	cfgPath := writeTestConfig(t, "alpha", "beta", "gamma")
	r := newTestReconciler(cfgPath, newMockNS(), newMockDaemon(), newMockRouting())

	desired, err := r.DesiredState()
	if err != nil {
		t.Fatalf("DesiredState: %v", err)
	}
	if len(desired) != 3 {
		t.Errorf("len(desired) = %d, want 3", len(desired))
	}
	for _, id := range []string{"alpha", "beta", "gamma"} {
		if _, ok := desired[id]; !ok {
			t.Errorf("missing tailnet %q in desired state", id)
		}
	}
}

func TestDiff_CreateAll(t *testing.T) {
	// Desired: 3 tailnets. Actual: 0. Should create all.
	cfgPath := writeTestConfig(t, "a", "b", "c")
	ns := newMockNS()
	dm := newMockDaemon()
	rt := newMockRouting()
	r := newTestReconciler(cfgPath, ns, dm, rt)

	desired, _ := r.DesiredState()
	actual := make(map[string]*TailnetState) // empty

	actions := r.Diff(desired, actual)

	// Two-phase reconcile: new tailnets get create_ns + start_daemon only (no sync_routes).
	// Route sync happens on the next cycle once daemons are healthy.
	if len(actions) != 6 {
		t.Errorf("len(actions) = %d, want 6 (3 tailnets x 2 actions: create_ns + start_daemon)", len(actions))
		for _, a := range actions {
			t.Logf("  %s", a)
		}
	}

	counts := countActions(actions)
	if counts[ActionCreateNS] != 3 {
		t.Errorf("create_ns = %d, want 3", counts[ActionCreateNS])
	}
	if counts[ActionStartDaemon] != 3 {
		t.Errorf("start_daemon = %d, want 3", counts[ActionStartDaemon])
	}
}

func TestDiff_DeleteExtra(t *testing.T) {
	// Desired: 2 tailnets. Actual: 3. Should delete 1.
	cfgPath := writeTestConfig(t, "keep1", "keep2")
	ns := newMockNS()
	dm := newMockDaemon()
	rt := newMockRouting()
	r := newTestReconciler(cfgPath, ns, dm, rt)

	desired, _ := r.DesiredState()
	actual := map[string]*TailnetState{
		"keep1":  {ID: "keep1", NsName: "ns-keep1", NsExists: true, DaemonHealthy: true},
		"keep2":  {ID: "keep2", NsName: "ns-keep2", NsExists: true, DaemonHealthy: true},
		"remove": {ID: "remove", NsName: "ns-remove", NsExists: true, DaemonHealthy: true},
	}

	actions := r.Diff(desired, actual)

	// Should have stop + delete for "remove", plus sync_routes for keep1 and keep2
	stopCount := countActions(actions)[ActionStopDaemon]
	deleteCount := countActions(actions)[ActionDeleteNS]
	if stopCount != 1 {
		t.Errorf("stop_daemon = %d, want 1", stopCount)
	}
	if deleteCount != 1 {
		t.Errorf("delete_ns = %d, want 1", deleteCount)
	}
}

func TestDiff_NoChanges(t *testing.T) {
	// Desired == Actual, all healthy. Only sync_routes actions.
	cfgPath := writeTestConfig(t, "x", "y")
	r := newTestReconciler(cfgPath, newMockNS(), newMockDaemon(), newMockRouting())

	desired, _ := r.DesiredState()
	actual := map[string]*TailnetState{
		"x": {ID: "x", NsName: "ns-x", NsExists: true, DaemonHealthy: true},
		"y": {ID: "y", NsName: "ns-y", NsExists: true, DaemonHealthy: true},
	}

	actions := r.Diff(desired, actual)

	counts := countActions(actions)
	if counts[ActionCreateNS] != 0 {
		t.Errorf("create_ns = %d, want 0", counts[ActionCreateNS])
	}
	if counts[ActionDeleteNS] != 0 {
		t.Errorf("delete_ns = %d, want 0", counts[ActionDeleteNS])
	}
	// Should only have sync_routes
	if counts[ActionSyncRoutes] != 2 {
		t.Errorf("sync_routes = %d, want 2", counts[ActionSyncRoutes])
	}
}

func TestDiff_UnhealthyDaemon(t *testing.T) {
	cfgPath := writeTestConfig(t, "sick")
	r := newTestReconciler(cfgPath, newMockNS(), newMockDaemon(), newMockRouting())

	desired, _ := r.DesiredState()
	actual := map[string]*TailnetState{
		"sick": {ID: "sick", NsName: "ns-sick", NsExists: true, DaemonHealthy: false},
	}

	actions := r.Diff(desired, actual)

	counts := countActions(actions)
	if counts[ActionStartDaemon] != 1 {
		t.Errorf("start_daemon = %d, want 1 (restart unhealthy)", counts[ActionStartDaemon])
	}
	if counts[ActionCreateNS] != 0 {
		t.Errorf("create_ns = %d, want 0 (ns exists)", counts[ActionCreateNS])
	}
	// Restart path must also refresh DNS so tailscaled rebuilds its resolver
	// chain from resolv.conf — loading state from disk leaves MagicDNS wedged.
	if counts[ActionRefreshDNS] != 1 {
		t.Errorf("refresh_dns = %d, want 1 (restart path must refresh DNS)", counts[ActionRefreshDNS])
	}
	// And the refresh must come after the start.
	var startIdx, refreshIdx = -1, -1
	for i, a := range actions {
		if a.Type == ActionStartDaemon {
			startIdx = i
		}
		if a.Type == ActionRefreshDNS {
			refreshIdx = i
		}
	}
	if startIdx == -1 || refreshIdx == -1 || refreshIdx < startIdx {
		t.Errorf("refresh_dns must be scheduled after start_daemon; got start=%d refresh=%d", startIdx, refreshIdx)
	}
}

func TestApply_PartialFailure(t *testing.T) {
	cfgPath := writeTestConfig(t, "ok", "fail")
	ns := newMockNS()
	dm := newMockDaemon()
	dm.startErr["fail"] = fmt.Errorf("simulated failure")
	rt := newMockRouting()
	r := newTestReconciler(cfgPath, ns, dm, rt)

	actions := []Action{
		{Type: ActionStartDaemon, TailnetID: "ok", NsName: "ns-ok"},
		{Type: ActionStartDaemon, TailnetID: "fail", NsName: "ns-fail"},
	}

	r.Apply(actions)

	// "ok" should succeed, "fail" should have failure count
	counts := r.FailureCounts()
	if counts["fail"] != 1 {
		t.Errorf("fail failure count = %d, want 1", counts["fail"])
	}
	if counts["ok"] != 0 {
		t.Errorf("ok failure count = %d, want 0", counts["ok"])
	}
}

func TestApply_ErrorStateAfterMaxFailures(t *testing.T) {
	cfgPath := writeTestConfig(t, "bad")
	ns := newMockNS()
	dm := newMockDaemon()
	dm.startErr["bad"] = fmt.Errorf("always fails")
	rt := newMockRouting()
	r := newTestReconciler(cfgPath, ns, dm, rt)

	action := Action{Type: ActionStartDaemon, TailnetID: "bad", NsName: "ns-bad"}

	// Fail MaxFailures times
	for i := 0; i < MaxFailures; i++ {
		r.Apply([]Action{action})
	}

	errors := r.ErrorStates()
	if !errors["bad"] {
		t.Error("expected 'bad' to be in error state after 3 failures")
	}

	// Diff should skip tailnets in error state
	desired := map[string]config.Tailnet{"bad": {ID: "bad"}}
	actual := make(map[string]*TailnetState)
	actions := r.Diff(desired, actual)
	if len(actions) != 0 {
		t.Errorf("len(actions) = %d, want 0 (error state should be skipped)", len(actions))
	}
}

func TestResetError(t *testing.T) {
	cfgPath := writeTestConfig(t, "recover")
	ns := newMockNS()
	dm := newMockDaemon()
	dm.startErr["recover"] = fmt.Errorf("fails")
	rt := newMockRouting()
	r := newTestReconciler(cfgPath, ns, dm, rt)

	// Push into error state
	action := Action{Type: ActionStartDaemon, TailnetID: "recover", NsName: "ns-recover"}
	for i := 0; i < MaxFailures; i++ {
		r.Apply([]Action{action})
	}

	if !r.ErrorStates()["recover"] {
		t.Fatal("expected error state")
	}

	// Reset
	r.ResetError("recover")

	if r.ErrorStates()["recover"] {
		t.Error("expected error state to be cleared")
	}
	if r.FailureCounts()["recover"] != 0 {
		t.Error("expected failure count to be cleared")
	}
}

func TestReconcile_FullCycle(t *testing.T) {
	cfgPath := writeTestConfig(t, "alpha", "beta")
	ns := newMockNS()
	dm := newMockDaemon()
	rt := newMockRouting()
	r := newTestReconciler(cfgPath, ns, dm, rt)

	if err := r.Reconcile(); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	// After reconcile, namespaces should exist and daemons should be healthy
	if !ns.namespaces["ns-alpha"] {
		t.Error("ns-alpha should exist")
	}
	if !ns.namespaces["ns-beta"] {
		t.Error("ns-beta should exist")
	}
	if !dm.healthy["alpha"] {
		t.Error("alpha daemon should be healthy")
	}
	if !dm.healthy["beta"] {
		t.Error("beta daemon should be healthy")
	}

	// Events should have been emitted
	events := r.Events()
	if len(events) == 0 {
		t.Error("expected events to be emitted")
	}
}

func TestReconcile_Converges(t *testing.T) {
	cfgPath := writeTestConfig(t, "stable")
	ns := newMockNS()
	dm := newMockDaemon()
	rt := newMockRouting()
	r := newTestReconciler(cfgPath, ns, dm, rt)

	// First reconcile creates everything
	r.Reconcile()

	// Second reconcile should find everything healthy
	r.Reconcile()

	// After first reconcile, mocks mark daemons as healthy. Second reconcile
	// should find healthy daemons and emit sync_routes actions (not "no changes needed").
	events := r.Events()
	hasReconcileComplete := false
	for _, e := range events {
		if e.Type == "reconcile_complete" {
			hasReconcileComplete = true
		}
	}
	if !hasReconcileComplete {
		t.Error("expected at least one reconcile_complete event")
	}
}

func TestLoop_CancelledContext(t *testing.T) {
	cfgPath := writeTestConfig(t)
	r := newTestReconciler(cfgPath, newMockNS(), newMockDaemon(), newMockRouting())

	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan error, 1)
	go func() {
		done <- r.Loop(ctx)
	}()

	// Let it run one cycle
	time.Sleep(100 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Loop returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Loop did not stop after context cancellation")
	}
}

func TestDesiredState_MissingConfig(t *testing.T) {
	r := newTestReconciler("/nonexistent/config.yaml", newMockNS(), newMockDaemon(), newMockRouting())
	_, err := r.DesiredState()
	if err == nil {
		t.Fatal("expected error for missing config")
	}
}

func TestEvents_MaxCap(t *testing.T) {
	cfgPath := writeTestConfig(t)
	r := newTestReconciler(cfgPath, newMockNS(), newMockDaemon(), newMockRouting())

	// Emit more than 1000 events
	for i := 0; i < 1010; i++ {
		r.emit("test", "x", fmt.Sprintf("event-%d", i))
	}

	events := r.Events()
	if len(events) != 1000 {
		t.Errorf("len(events) = %d, want 1000 (capped)", len(events))
	}
	// Oldest should be event-10 (first 10 were dropped)
	if events[0].Message != "event-10" {
		t.Errorf("oldest event = %q, want %q", events[0].Message, "event-10")
	}
}

func TestLockPathFor(t *testing.T) {
	// In non-root test environments, falls back to config file's directory
	got := lockPathFor("/tmp/test.yaml")
	// Should always produce a valid path ending in .hydrascale.lock
	if !strings.HasSuffix(got, ".hydrascale.lock") {
		t.Errorf("lockPathFor: expected path ending in .hydrascale.lock, got %q", got)
	}
	// With a relative path, should still produce a valid lock path
	got2 := lockPathFor("test-config.yaml")
	if !strings.HasSuffix(got2, ".hydrascale.lock") {
		t.Errorf("lockPathFor (relative): expected path ending in .hydrascale.lock, got %q", got2)
	}
}

func TestAcquireLock(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, ".test.lock")

	unlock, err := acquireLock(lockPath)
	if err != nil {
		t.Fatalf("acquireLock: %v", err)
	}

	// Lock file should exist
	if _, err := os.Stat(lockPath); os.IsNotExist(err) {
		t.Error("lock file should exist")
	}

	unlock()
}

func TestShutdown_StopsAllDaemons(t *testing.T) {
	cfgPath := writeTestConfig(t, "one", "two", "three")
	ns := newMockNS()
	dm := newMockDaemon()
	rt := newMockRouting()

	// Simulate 3 healthy namespaces
	for _, id := range []string{"one", "two", "three"} {
		nsName := ns.GetName(id)
		ns.namespaces[nsName] = true
		dm.healthy[id] = true
	}

	r := newTestReconciler(cfgPath, ns, dm, rt)

	if err := r.Shutdown(); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	// All daemons should have been stopped
	for _, id := range []string{"one", "two", "three"} {
		if dm.healthy[id] {
			t.Errorf("daemon %s should have been stopped", id)
		}
	}

	// Check for shutdown_complete event
	events := r.Events()
	found := false
	for _, e := range events {
		if e.Type == "shutdown_complete" {
			found = true
			break
		}
	}
	if !found {
		t.Error("expected shutdown_complete event")
	}
}

func TestLastErrors_TracksErrors(t *testing.T) {
	cfgPath := writeTestConfig(t, "ok", "fail")
	ns := newMockNS()
	dm := newMockDaemon()
	dm.startErr["fail"] = fmt.Errorf("simulated failure")
	rt := newMockRouting()
	r := newTestReconciler(cfgPath, ns, dm, rt)

	actions := []Action{
		{Type: ActionStartDaemon, TailnetID: "ok", NsName: "ns-ok"},
		{Type: ActionStartDaemon, TailnetID: "fail", NsName: "ns-fail"},
	}

	r.Apply(actions)

	lastErrors := r.LastErrors()
	if _, ok := lastErrors["fail"]; !ok {
		t.Error("expected LastErrors to contain 'fail'")
	}
	if lastErrors["fail"] == "" {
		t.Error("expected non-empty error message for 'fail'")
	}
	if _, ok := lastErrors["ok"]; ok {
		t.Error("expected LastErrors to NOT contain 'ok'")
	}
}

func TestDiff_ControlURL(t *testing.T) {
	cfgPath := writeTestConfig(t)
	r := newTestReconciler(cfgPath, newMockNS(), newMockDaemon(), newMockRouting())

	desired := map[string]config.Tailnet{
		"hs": {ID: "hs", AuthKey: "key1", ControlURL: "https://headscale.example.com"},
	}
	actual := map[string]*TailnetState{}

	actions := r.Diff(desired, actual)

	var authAction *Action
	for i := range actions {
		if actions[i].Type == ActionAuthDaemon {
			authAction = &actions[i]
			break
		}
	}

	if authAction == nil {
		t.Fatal("expected ActionAuthDaemon in diff output")
	}
	if authAction.ControlURL != "https://headscale.example.com" {
		t.Errorf("ControlURL = %q, want %q", authAction.ControlURL, "https://headscale.example.com")
	}
}

// TestGetTailscaleStatus_HappyPath verifies that GetTailscaleStatus returns the
// daemon's TailscaleStatus when the tailnet ID is present in config.
func TestGetTailscaleStatus_HappyPath(t *testing.T) {
	cfgPath := writeTestConfig(t, "myriad")
	dm := newMockDaemon()
	dm.statusResult = &daemon.TailscaleStatus{
		Self: daemon.StatusNode{TailscaleIPs: []string{"100.64.0.1"}},
	}
	r := newTestReconciler(cfgPath, newMockNS(), dm, newMockRouting())
	status, err := r.GetTailscaleStatus(context.Background(), "myriad")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if status == nil {
		t.Fatal("expected non-nil status")
	}
	if len(status.Self.TailscaleIPs) == 0 || status.Self.TailscaleIPs[0] != "100.64.0.1" {
		t.Errorf("TailscaleIPs = %v, want [100.64.0.1]", status.Self.TailscaleIPs)
	}
}

// TestGetTailscaleStatus_DesiredStateFailure verifies that GetTailscaleStatus
// propagates errors from DesiredState() (e.g., missing or unreadable config).
func TestGetTailscaleStatus_DesiredStateFailure(t *testing.T) {
	// Point the reconciler at a path that doesn't exist so DesiredState fails.
	r := newTestReconciler("/nonexistent/path/config.yaml", newMockNS(), newMockDaemon(), newMockRouting())
	_, err := r.GetTailscaleStatus(context.Background(), "anytailnet")
	if err == nil {
		t.Fatal("expected error from GetTailscaleStatus when config is missing, got nil")
	}
}

// TestGetTailscaleStatus_NotFound verifies that GetTailscaleStatus returns
// ErrTailnetNotFound (wrapped) when the requested ID is not in config.
func TestGetTailscaleStatus_NotFound(t *testing.T) {
	cfgPath := writeTestConfig(t, "other")
	r := newTestReconciler(cfgPath, newMockNS(), newMockDaemon(), newMockRouting())
	_, err := r.GetTailscaleStatus(context.Background(), "nonexistent")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !errors.Is(err, ErrTailnetNotFound) {
		t.Errorf("expected errors.Is(err, ErrTailnetNotFound) but got: %v", err)
	}
}

// --- Helpers ---

func countActions(actions []Action) map[ActionType]int {
	counts := make(map[ActionType]int)
	for _, a := range actions {
		counts[a.Type]++
	}
	return counts
}
