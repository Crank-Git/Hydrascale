package reconciler

import (
	"errors"
	"strings"
	"testing"
)

func TestHealthWordMapsEachBackendState(t *testing.T) {
	tests := map[string]string{
		"Running":          "healthy",
		"NeedsLogin":       "not authenticated",
		"NeedsMachineAuth": "not authenticated",
		"NoState":          "starting",
		"Starting":         "starting",
		"Stopped":          "stopped",
		"":                 "starting",
	}
	for state, want := range tests {
		if got := HealthWord(state); got != want {
			t.Errorf("HealthWord(%q) = %q, want %q", state, got, want)
		}
	}
}

func TestActualStateReportsTheHealthWordOfEachBackendState(t *testing.T) {
	for state, want := range map[string]string{
		"Running": "healthy", "NeedsLogin": "not authenticated", "NeedsMachineAuth": "not authenticated",
		"NoState": "starting", "Starting": "starting", "Stopped": "stopped",
	} {
		cfgPath := writeTestConfig(t, "alpha")
		ns := newMockNS()
		ns.namespaces["ns-alpha"] = true
		dm := newMockDaemon()
		dm.backendState = map[string]string{"alpha": state}
		r := newTestReconciler(cfgPath, ns, dm, newMockRouting())

		actual, err := r.ActualState()
		if err != nil {
			t.Fatalf("ActualState: %v", err)
		}
		got := actual["alpha"]
		if got.BackendState != state || got.Health != want || !got.DaemonHealthy {
			t.Errorf("%s: BackendState=%q Health=%q DaemonHealthy=%v, want health %q", state, got.BackendState, got.Health, got.DaemonHealthy, want)
		}
	}
}

func TestActualStateMarksTheDaemonDownWhenTheStatusQueryFails(t *testing.T) {
	cfgPath := writeTestConfig(t, "alpha")
	ns := newMockNS()
	ns.namespaces["ns-alpha"] = true
	dm := newMockDaemon()
	dm.healthErr = errors.New("status failed")
	r := newTestReconciler(cfgPath, ns, dm, newMockRouting())

	actual, _ := r.ActualState()
	if got := actual["alpha"]; got.DaemonHealthy || got.Health != "" {
		t.Errorf("DaemonHealthy=%v Health=%q, want down with no health word", got.DaemonHealthy, got.Health)
	}
}

func TestFiveTicksWithNeedsLoginStartNoRestart(t *testing.T) {
	cfgPath := writeAccessConfig(t, "", "alpha")
	ns := newMockNS()
	ns.namespaces["ns-alpha"] = true
	dm := newMockDaemon()
	dm.backendState = map[string]string{"alpha": "NeedsLogin"}
	r := newTestReconciler(cfgPath, ns, dm, newMockRouting())
	r.SetChainWriter(&fakeChainWriter{})

	for i := 0; i < 5; i++ {
		if err := r.Reconcile(); err != nil {
			t.Fatalf("Reconcile %d: %v", i, err)
		}
	}
	dm.mu.Lock()
	started := len(dm.allowedStart)
	dm.mu.Unlock()
	if started != 0 {
		t.Errorf("tailscaled started for %d tailnets, want 0", started)
	}
}

func TestAFailedStatusQueryStillRestartsTailscaled(t *testing.T) {
	cfgPath := writeTestConfig(t, "sick")
	r := newTestReconciler(cfgPath, newMockNS(), newMockDaemon(), newMockRouting())
	desired, _ := r.DesiredState()
	actual := map[string]*TailnetState{
		"sick": {ID: "sick", NsName: "ns-sick", NsExists: true, DaemonHealthy: false},
	}
	if got := countActions(r.Diff(desired, actual))[ActionStartDaemon]; got != 1 {
		t.Errorf("start_daemon = %d, want 1", got)
	}
}

func TestNeedsLoginWithFailedForwardingNamesTheSysctl(t *testing.T) {
	cfgPath := writeAccessConfig(t, "", "alpha")
	ns := newMockNS()
	ns.namespaces["ns-alpha"] = true
	ns.hostFwdErr = errors.New("permission denied")
	dm := newMockDaemon()
	dm.backendState = map[string]string{"alpha": "NeedsLogin"}
	r := newTestReconciler(cfgPath, ns, dm, newMockRouting())
	r.SetChainWriter(&fakeChainWriter{})

	for i := 0; i < 3; i++ {
		if err := r.Reconcile(); err != nil {
			t.Fatalf("Reconcile: %v", err)
		}
	}
	var found int
	for _, e := range r.Events() {
		if e.Type == "tailnet.not_authenticated" {
			found++
			if e.TailnetID != "alpha" || !strings.Contains(e.Message, "net.ipv4.ip_forward") {
				t.Errorf("event %+v does not name the sysctl", e)
			}
		}
	}
	if found != 1 {
		t.Errorf("recorded %d tailnet.not_authenticated events in 3 ticks, want 1", found)
	}
}

func TestNeedsLoginWithWorkingForwardingNamesNoSysctl(t *testing.T) {
	cfgPath := writeAccessConfig(t, "", "alpha")
	ns := newMockNS()
	ns.namespaces["ns-alpha"] = true
	dm := newMockDaemon()
	dm.backendState = map[string]string{"alpha": "NeedsLogin"}
	r := newTestReconciler(cfgPath, ns, dm, newMockRouting())
	r.SetChainWriter(&fakeChainWriter{})
	_ = r.Reconcile()
	for _, e := range r.Events() {
		if e.Type == "tailnet.not_authenticated" && strings.Contains(e.Message, "ip_forward") {
			t.Errorf("event names the sysctl though the write worked: %+v", e)
		}
	}
}

func TestAStartingTailnetWithFailedForwardingNamesTheSysctl(t *testing.T) {
	cfgPath := writeAccessConfig(t, "", "alpha")
	ns := newMockNS()
	ns.namespaces["ns-alpha"] = true
	ns.hostFwdErr = errors.New("permission denied")
	dm := newMockDaemon()
	dm.backendState = map[string]string{"alpha": "NoState"}
	r := newTestReconciler(cfgPath, ns, dm, newMockRouting())
	r.SetChainWriter(&fakeChainWriter{})

	for i := 0; i < 3; i++ {
		if err := r.Reconcile(); err != nil {
			t.Fatalf("Reconcile: %v", err)
		}
	}
	var found int
	for _, e := range r.Events() {
		if e.Type == "tailnet.starting" {
			found++
			if e.TailnetID != "alpha" || !strings.Contains(e.Message, "net.ipv4.ip_forward") {
				t.Errorf("event %+v does not name the sysctl", e)
			}
		}
	}
	if found != 1 {
		t.Errorf("recorded %d tailnet.starting events in 3 ticks, want 1", found)
	}
}

func TestAStartingTailnetWithWorkingForwardingRecordsNoEvent(t *testing.T) {
	cfgPath := writeAccessConfig(t, "", "alpha")
	ns := newMockNS()
	ns.namespaces["ns-alpha"] = true
	dm := newMockDaemon()
	dm.backendState = map[string]string{"alpha": "NoState"}
	r := newTestReconciler(cfgPath, ns, dm, newMockRouting())
	r.SetChainWriter(&fakeChainWriter{})
	_ = r.Reconcile()
	for _, e := range r.Events() {
		if e.Type == "tailnet.starting" {
			t.Errorf("recorded an event though the write worked: %+v", e)
		}
	}
}
