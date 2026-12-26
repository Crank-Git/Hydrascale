package reconciler

import (
	"os"
	"strings"
	"testing"

	"hydrascale/internal/access"
	"hydrascale/internal/config"
	"hydrascale/internal/execx"
)

// foreignDropEvents returns the access.foreign_drop events that the Reconciler recorded.
func foreignDropEvents(r *Reconciler) []Event {
	var got []Event
	for _, e := range r.Events() {
		if e.Type == "access.foreign_drop" {
			got = append(got, e)
		}
	}
	return got
}

// nftReconciler returns a Reconciler on the given backend that reads the ruleset from rec.
func nftReconciler(t *testing.T, backend string, rec *execx.Recorder) *Reconciler {
	t.Helper()
	cfgPath := writeAccessConfig(t, "", "alpha")
	r := New(cfgPath, newMockNS(), newMockDaemon(), 1e9, nil, "10.200.0.0/16",
		WithFirewallBackend(backend))
	rec.Script(execx.Result{Output: []byte("1.106.5\n")}, "tailscaled", "--version")
	r.SetRunner(rec)
	return r
}

func scriptRuleset(t *testing.T, rec *execx.Recorder, fixture string) {
	t.Helper()
	raw, err := os.ReadFile("../access/testdata/" + fixture)
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	rec.Script(execx.Result{Output: raw}, "nft", "-j", "list", "ruleset")
}

func TestTheReconcilerRecordsTheForeignDropOfAnIptablesNftTable(t *testing.T) {
	rec := execx.NewRecorder(t)
	r := nftReconciler(t, config.BackendNftables, rec)
	scriptRuleset(t, rec, "ruleset_docker_nft.json")

	if err := r.Reconcile(); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got := foreignDropEvents(r)
	if len(got) != 1 {
		t.Fatalf("recorded %d access.foreign_drop events, want 1", len(got))
	}
	if !strings.Contains(got[0].Message, "ip filter FORWARD") {
		t.Errorf("message %q does not name ip filter FORWARD", got[0].Message)
	}
	if !strings.Contains(got[0].Message, access.ForeignDropRemedies) {
		t.Errorf("message %q does not name the remedies", got[0].Message)
	}
}

func TestTheReconcilerRecordsTheForeignDropOfADockerTable(t *testing.T) {
	rec := execx.NewRecorder(t)
	r := nftReconciler(t, config.BackendNftables, rec)
	scriptRuleset(t, rec, "ruleset_docker_table.json")

	if err := r.Reconcile(); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got := foreignDropEvents(r)
	if len(got) != 1 || !strings.Contains(got[0].Message, "ip docker-filter forward") {
		t.Errorf("events %+v, want one that names ip docker-filter forward", got)
	}
}

func TestTheReconcilerRecordsNoForeignDropEventOnAnUnchangedTick(t *testing.T) {
	rec := execx.NewRecorder(t)
	r := nftReconciler(t, config.BackendNftables, rec)
	scriptRuleset(t, rec, "ruleset_docker_nft.json")

	for i := 0; i < 3; i++ {
		if err := r.Reconcile(); err != nil {
			t.Fatalf("Reconcile: %v", err)
		}
	}
	if got := foreignDropEvents(r); len(got) != 1 {
		t.Fatalf("recorded %d events for three ticks of one set, want 1", len(got))
	}

	scriptRuleset(t, rec, "ruleset_docker_table.json")
	if err := r.Reconcile(); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if got := foreignDropEvents(r); len(got) != 2 {
		t.Fatalf("recorded %d events after the set changed, want 2", len(got))
	}
}

func TestTheReconcilerRecordsNoForeignDropEventForAHostWithoutForeignDrops(t *testing.T) {
	rec := execx.NewRecorder(t)
	r := nftReconciler(t, config.BackendNftables, rec)
	scriptRuleset(t, rec, "ruleset_no_drop.json")

	if err := r.Reconcile(); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if got := foreignDropEvents(r); len(got) != 0 {
		t.Errorf("recorded %+v, want no event", got)
	}
}

func TestTheReconcilerReadsNoRulesetOnTheIptablesBackend(t *testing.T) {
	rec := execx.NewRecorder(t)
	r := nftReconciler(t, config.BackendIptables, rec)

	if err := r.Reconcile(); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	for _, c := range rec.Calls() {
		if c.Name == "nft" {
			t.Errorf("ran %s on the iptables backend", c)
		}
	}
}

func TestTheReconcilerRecordsTheHookOfTsInputWithTheRemedies(t *testing.T) {
	rec := execx.NewRecorder(t)
	r := nftReconciler(t, config.BackendNftables, rec)
	r.configPath = writeAccessConfig(t, "host_access: true\n", "alpha")
	rec.Script(execx.Result{Output: []byte(`{"nftables":[` +
		`{"chain":{"family":"ip","table":"filter","name":"INPUT","type":"filter","hook":"input","prio":0,"policy":"accept"}},` +
		`{"rule":{"family":"ip","table":"filter","chain":"ts-input","expr":[{"drop":null}]}},` +
		`{"rule":{"family":"ip","table":"filter","chain":"INPUT","expr":[{"jump":{"target":"ts-input"}}]}}]}`)},
		"nft", "-j", "list", "ruleset")

	if err := r.Reconcile(); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got := foreignDropEvents(r)
	if len(got) != 1 {
		t.Fatalf("recorded %d access.foreign_drop events, want 1", len(got))
	}
	for _, want := range []string{"ip filter INPUT jumps to ts-input", access.TailscaleHookRemedies} {
		if !strings.Contains(got[0].Message, want) {
			t.Errorf("message %q does not hold %q", got[0].Message, want)
		}
	}
}

func TestTheReconcilerRecordsNoHookOfTsInputWithoutHostAccess(t *testing.T) {
	rec := execx.NewRecorder(t)
	r := nftReconciler(t, config.BackendNftables, rec)
	rec.Script(execx.Result{Output: []byte(`{"nftables":[` +
		`{"chain":{"family":"ip","table":"filter","name":"INPUT","type":"filter","hook":"input","prio":0,"policy":"accept"}},` +
		`{"rule":{"family":"ip","table":"filter","chain":"ts-input","expr":[{"drop":null}]}},` +
		`{"rule":{"family":"ip","table":"filter","chain":"INPUT","expr":[{"jump":{"target":"ts-input"}}]}}]}`)},
		"nft", "-j", "list", "ruleset")

	if err := r.Reconcile(); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if got := foreignDropEvents(r); len(got) != 0 {
		t.Errorf("recorded %v, want none", got)
	}
}
