package daemon

import (
	"path/filepath"
	"strings"
	"testing"

	"hydrascale/internal/execx"
)

type recordedEvent struct{ typ, tailnet, msg string }

func healthArgs(base string) []string {
	return []string{"netns", "exec", "ns-corp", "tailscale",
		"--socket=" + filepath.Join(base, "corp", "tailscaled.sock"), "status", "--json"}
}

var listRulesetArgs = []string{"netns", "exec", "ns-corp", "nft", "-j", "list", "ruleset"}

const runningJSON = `{"BackendState":"Running"}`

func modeManager(t *testing.T, backend, ruleset string) (*RealManager, *[]recordedEvent, string) {
	t.Helper()
	base := t.TempDir()
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte(runningJSON)}, "ip", healthArgs(base)...)
	rec.Script(execx.Result{Output: []byte(ruleset)}, "ip", listRulesetArgs...)
	var events []recordedEvent
	m := &RealManager{Runner: rec, StateDir: base, FirewallBackend: backend,
		OnEvent: func(typ, tailnet, msg string) { events = append(events, recordedEvent{typ, tailnet, msg}) }}
	return m, &events, base
}

const noTailscaled = `{"nftables":[{"table":{"family":"inet","name":"hydrascale"}}]}`
const tables = `{"table":{"family":"inet","name":"hydrascale"}},{"table":{"family":"ip","name":"filter"}}`

// withNative holds a rule of tailscaled with a native mark expression, as the mode
// nftables writes it.
const withNative = `{"nftables":[` + tables + `,{"rule":{"family":"ip","table":"filter","chain":"ts-forward",` +
	`"expr":[{"match":{}},{"counter":{}},{"mangle":{}}]}}]}`

// withXT holds the same rule as the mode iptables-nft writes it: an xt target.
const withXT = `{"nftables":[` + tables + `,{"rule":{"family":"ip","table":"filter","chain":"ts-forward",` +
	`"expr":[{"match":{}},{"counter":{}},{"xt":{"type":"target","name":"MARK"}}]}}]}`

func TestStartPassesTheFirewallModeToTailscaledOnlyForNftables(t *testing.T) {
	for backend, want := range map[string]bool{"nftables": true, "iptables": false} {
		base := t.TempDir()
		call := startCall(t, base)
		rec := execx.NewRecorder(t)
		rec.ScriptStart(execx.StartResult{Pid: 4321}, call.Name, call.Args...)
		m := &RealManager{Runner: rec, Starter: rec, StateDir: base, FirewallBackend: backend}
		if err := m.Start("corp", "ns-corp", false); err != nil {
			t.Fatalf("Start: %v", err)
		}
		specs := rec.Specs()
		if len(specs) != 1 {
			t.Fatalf("specs = %d, want 1", len(specs))
		}
		if got := envHas(specs[0].Env, "TS_DEBUG_FIREWALL_MODE=nftables"); got != want {
			t.Errorf("backend %s: variable set = %v, want %v", backend, got, want)
		}
	}
}

func TestCheckHealthRecordsTheTailscaledModeWhenNoTailscaledTableExists(t *testing.T) {
	m, events, _ := modeManager(t, "nftables", noTailscaled)
	for i := 0; i < 5; i++ {
		if _, err := m.CheckHealth("ns-corp", "corp"); err != nil {
			t.Fatalf("CheckHealth: %v", err)
		}
	}
	if len(*events) != 1 {
		t.Fatalf("events = %v, want exactly one", *events)
	}
	e := (*events)[0]
	if e.typ != "access.tailscaled_mode" || e.tailnet != "corp" || !strings.Contains(e.msg, "inet hydrascale") {
		t.Errorf("event = %+v, want access.tailscaled_mode naming the tables found", e)
	}
}

func TestCheckHealthRecordsTheTailscaledModeWhenTailscaledUsesIptablesNft(t *testing.T) {
	m, events, _ := modeManager(t, "nftables", withXT)
	if _, err := m.CheckHealth("ns-corp", "corp"); err != nil {
		t.Fatal(err)
	}
	if len(*events) != 1 || !strings.Contains((*events)[0].msg, "iptables-nft") {
		t.Errorf("events = %v, want one that names iptables-nft", *events)
	}
}

func TestCheckHealthRecordsNothingWhenTailscaledWroteNativeRules(t *testing.T) {
	m, events, _ := modeManager(t, "nftables", withNative)
	if _, err := m.CheckHealth("ns-corp", "corp"); err != nil {
		t.Fatal(err)
	}
	if len(*events) != 0 {
		t.Errorf("events = %v, want none", *events)
	}
}

func TestCheckHealthReadsNoTablesWithTheIptablesBackend(t *testing.T) {
	m, events, _ := modeManager(t, "iptables", noTailscaled)
	if _, err := m.CheckHealth("ns-corp", "corp"); err != nil {
		t.Fatal(err)
	}
	if len(*events) != 0 {
		t.Errorf("events = %v, want none", *events)
	}
	for _, c := range m.Runner.(*execx.Recorder).Calls() {
		if strings.Contains(c.String(), "nft") {
			t.Errorf("unexpected call %q", c.String())
		}
	}
}

func TestCheckHealthReadsTablesOnlyWhenTailscaledRuns(t *testing.T) {
	m, events, base := modeManager(t, "nftables", noTailscaled)
	rec := m.Runner.(*execx.Recorder)
	rec.Script(execx.Result{Output: []byte(`{"BackendState":"NeedsLogin"}`)}, "ip", healthArgs(base)...)
	if _, err := m.CheckHealth("ns-corp", "corp"); err != nil {
		t.Fatal(err)
	}
	if len(*events) != 0 {
		t.Errorf("events = %v, want none before Running", *events)
	}
}

func TestCheckHealthWaitsThreeChecksBeforeItRecordsMissingChains(t *testing.T) {
	m, events, _ := modeManager(t, "nftables", noTailscaled)
	for i := 1; i <= 2; i++ {
		if _, err := m.CheckHealth("ns-corp", "corp"); err != nil {
			t.Fatal(err)
		}
		if len(*events) != 0 {
			t.Fatalf("after check %d events = %v, want none", i, *events)
		}
	}
	if _, err := m.CheckHealth("ns-corp", "corp"); err != nil {
		t.Fatal(err)
	}
	if len(*events) != 1 {
		t.Errorf("after check 3 events = %v, want one", *events)
	}
}

func TestCheckHealthRecordsNothingWhenTheChainsAppearOnTheSecondCheck(t *testing.T) {
	m, events, base := modeManager(t, "nftables", noTailscaled)
	rec := m.Runner.(*execx.Recorder)
	if _, err := m.CheckHealth("ns-corp", "corp"); err != nil {
		t.Fatal(err)
	}
	rec.Script(execx.Result{Output: []byte(withNative)}, "ip", listRulesetArgs...)
	for i := 0; i < 4; i++ {
		if _, err := m.CheckHealth("ns-corp", "corp"); err != nil {
			t.Fatal(err)
		}
	}
	_ = base
	if len(*events) != 0 {
		t.Errorf("events = %v, want none", *events)
	}
}

func TestARestartedTailscaledGetsANewModeCheck(t *testing.T) {
	m, events, base := modeManager(t, "nftables", noTailscaled)
	rec := m.Runner.(*execx.Recorder)
	call := startCall(t, base)
	rec.ScriptStart(execx.StartResult{Pid: 4321}, call.Name, call.Args...)
	m.Starter = rec

	for i := 0; i < 5; i++ {
		if _, err := m.CheckHealth("ns-corp", "corp"); err != nil {
			t.Fatalf("CheckHealth: %v", err)
		}
	}
	if len(*events) != 1 {
		t.Fatalf("events before the restart = %v, want one", *events)
	}
	if err := m.Start("corp", "ns-corp", false); err != nil {
		t.Fatalf("Start: %v", err)
	}
	for i := 0; i < 5; i++ {
		if _, err := m.CheckHealth("ns-corp", "corp"); err != nil {
			t.Fatalf("CheckHealth: %v", err)
		}
	}
	if len(*events) != 2 {
		t.Errorf("events after the restart = %v, want a second one", *events)
	}
}
