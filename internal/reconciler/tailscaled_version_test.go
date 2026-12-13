package reconciler

import (
	"strings"
	"testing"

	"hydrascale/internal/execx"
)

func versionEvents(r *Reconciler) []Event {
	var out []Event
	for _, e := range r.Events() {
		if e.Type == "tailscaled.version_unsafe" {
			out = append(out, e)
		}
	}
	return out
}

func TestReconcileRecordsAnEventForATailscaledOlderThanTheMinimum(t *testing.T) {
	cfgPath := writeTestConfig(t, "alpha")
	ns, dm := newMockNS(), newMockDaemon()
	r := newTestReconciler(cfgPath, ns, dm, newMockRouting())
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte("1.104.3\n")}, "tailscaled", "--version")
	r.SetRunner(rec)

	if err := r.Reconcile(); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	events := versionEvents(r)
	if len(events) != 1 {
		t.Fatalf("got %d tailscaled.version_unsafe events, want 1", len(events))
	}
	for _, want := range []string{"1.104.3", "1.104.4"} {
		if !strings.Contains(events[0].Message, want) {
			t.Errorf("message %q lacks %q", events[0].Message, want)
		}
	}
	if !ns.namespaces["ns-alpha"] || !dm.healthy["alpha"] {
		t.Error("the namespace and its daemon must still start")
	}
}

func TestReconcileChecksTheTailscaledVersionOnce(t *testing.T) {
	cfgPath := writeTestConfig(t, "alpha")
	r := newTestReconciler(cfgPath, newMockNS(), newMockDaemon(), newMockRouting())
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte("1.104.3\n")}, "tailscaled", "--version")
	r.SetRunner(rec)

	r.Reconcile()
	r.Reconcile()
	if n := len(versionEvents(r)); n != 1 {
		t.Errorf("got %d events after two ticks, want 1", n)
	}
	if n := len(rec.Calls()); n != 1 {
		t.Errorf("tailscaled --version ran %d times, want 1", n)
	}
}

func TestReconcileRecordsNoEventForASafeTailscaled(t *testing.T) {
	cfgPath := writeTestConfig(t, "alpha")
	r := newTestReconciler(cfgPath, newMockNS(), newMockDaemon(), newMockRouting())
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte("1.106.5\n")}, "tailscaled", "--version")
	r.SetRunner(rec)

	r.Reconcile()
	if n := len(versionEvents(r)); n != 0 {
		t.Errorf("got %d events, want 0", n)
	}
}

func TestReconcileRecordsAnEventForAVersionThatItCannotRead(t *testing.T) {
	cfgPath := writeTestConfig(t, "alpha")
	ns := newMockNS()
	r := newTestReconciler(cfgPath, ns, newMockDaemon(), newMockRouting())
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte("unknown\n")}, "tailscaled", "--version")
	r.SetRunner(rec)

	r.Reconcile()
	if n := len(versionEvents(r)); n != 1 {
		t.Errorf("got %d events, want 1", n)
	}
	if !ns.namespaces["ns-alpha"] {
		t.Error("the namespace must still start")
	}
}
