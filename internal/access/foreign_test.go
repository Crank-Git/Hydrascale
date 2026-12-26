package access

import (
	"os"
	"strings"
	"testing"

	"hydrascale/internal/nftables"
)

func decodeFixture(t *testing.T, name string) nftables.Ruleset {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	rs, err := nftables.Decode(raw)
	if err != nil {
		t.Fatalf("decode the fixture: %v", err)
	}
	return rs
}

func TestFindForeignDropsFindsAnIptablesNftTableWithPolicyDrop(t *testing.T) {
	got := FindForeignDrops(decodeFixture(t, "ruleset_docker_nft.json"))
	if len(got) != 1 {
		t.Fatalf("found %d foreign drops, want 1: %v", len(got), got)
	}
	want := ForeignDrop{Family: "ip", Table: "filter", Chain: "FORWARD", Hook: "forward", Priority: 0, Policy: "drop"}
	if got[0] != want {
		t.Errorf("foreign drop = %+v, want %+v", got[0], want)
	}
}

func TestFindForeignDropsIgnoresADropRuleUnderPolicyAccept(t *testing.T) {
	for _, d := range FindForeignDrops(decodeFixture(t, "ruleset_docker_nft.json")) {
		if d.Table == "docker-bridges" {
			t.Errorf("reported %+v, but its policy is accept", d)
		}
	}
}

func TestFindForeignDropsIgnoresTheTableOfTheDaemon(t *testing.T) {
	for _, d := range FindForeignDrops(decodeFixture(t, "ruleset_docker_nft.json")) {
		if d.Family == "inet" && d.Table == "hydrascale" {
			t.Errorf("reported the table of the daemon: %+v", d)
		}
	}
}

func TestFindForeignDropsFindsABaseChainOnTheInputHook(t *testing.T) {
	rs := nftables.Ruleset{Chains: []nftables.Chain{
		{Family: "inet", Table: "firewalld", Name: "filter_INPUT", Type: "filter", Hook: "input", Priority: 10, Policy: "drop"},
		{Family: "inet", Table: "firewalld", Name: "prerouting", Type: "filter", Hook: "prerouting", Policy: "drop"},
	}}
	got := FindForeignDrops(rs)
	if len(got) != 1 || got[0].Hook != "input" || got[0].Priority != 10 {
		t.Errorf("found %+v, want the one input chain at priority 10", got)
	}
}

func TestDescribeForeignDropsNamesFamilyTableChainHookPriorityAndPolicy(t *testing.T) {
	got := DescribeForeignDrops([]ForeignDrop{{Family: "ip", Table: "filter", Chain: "FORWARD", Hook: "forward", Priority: 0, Policy: "drop"}})
	for _, part := range []string{"ip", "filter", "FORWARD", "forward", "priority 0", "policy drop"} {
		if !strings.Contains(got, part) {
			t.Errorf("description %q lacks %q", got, part)
		}
	}
}

// The captures below come from the test host with the rules removed. Cell 1 is Docker on
// the iptables backend, and cell 2 is Docker on the nftables backend. In both cells the
// table ip filter of iptables-nft holds FORWARD with the policy drop.
func TestFindForeignDropsReadsTheCaptureOfTheTestHost(t *testing.T) {
	for _, name := range []string{"mars_cell1.json", "mars_cell2.json"} {
		got := FindForeignDrops(decodeFixture(t, name))
		if len(got) != 1 || got[0].Family != "ip" || got[0].Table != "filter" ||
			got[0].Chain != "FORWARD" || got[0].Hook != "forward" || got[0].Policy != "drop" {
			t.Errorf("%s: found %+v, want ip filter FORWARD", name, got)
		}
	}
}

func TestRefuseForwardDropsStopsForAForwardChainWithPolicyDrop(t *testing.T) {
	err := RefuseForwardDrops(decodeFixture(t, "ruleset_docker_nft.json"))
	if err == nil {
		t.Fatal("RefuseForwardDrops = nil, want a refusal")
	}
	for _, want := range []string{"ip filter FORWARD", ForeignDropRemedies} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not hold %q", err, want)
		}
	}
}

func TestRefuseForwardDropsPassesARulesetWithNoForwardDrop(t *testing.T) {
	if err := RefuseForwardDrops(decodeFixture(t, "ruleset_no_drop.json")); err != nil {
		t.Errorf("RefuseForwardDrops = %v, want nil", err)
	}
}

func TestForwardDropsOmitsADropOnTheInputHook(t *testing.T) {
	got := ForwardDrops([]ForeignDrop{{Hook: "input", Chain: "INPUT"}, {Hook: "forward", Chain: "FORWARD"}})
	if len(got) != 1 || got[0].Chain != "FORWARD" {
		t.Errorf("ForwardDrops = %v, want the forward chain alone", got)
	}
}

func TestTheRemediesNameBothWaysToRemoveTheDrop(t *testing.T) {
	for _, want := range []string{"firewall-backend", "nftables", "firewall_backend: iptables"} {
		if !strings.Contains(ForeignDropRemedies, want) {
			t.Errorf("the remedies do not name %q", want)
		}
	}
}

// cgnatRule is the rule that the host tailscaled v1.106.6 writes into ts-input for a
// source address of 100.64.0.0/10 on another interface, read on a host on 2026-12-26.
// verdict is drop, or return when the control server sets the node attribute
// disable-linux-cgnat-drop-rule.
func cgnatRule(verdict string) string {
	return `{"rule":{"family":"ip","table":"filter","chain":"ts-input","expr":[{"match":{"op":"==","left":{"payload":{"protocol":"ip","field":"saddr"}},"right":{"prefix":{"addr":"100.64.0.0","len":10}}}},{"match":{"op":"!=","left":{"meta":{"key":"iifname"}},"right":"tailscale0"}},{"counter":{"packets":0,"bytes":0}},{"` + verdict + `":null}]}}`
}

func tsInputRuleset(t *testing.T, jumpFrom string) nftables.Ruleset {
	t.Helper()
	return tsInputRulesetWith(t, jumpFrom, "drop")
}

func tsInputRulesetWith(t *testing.T, jumpFrom, verdict string) nftables.Ruleset {
	t.Helper()
	raw := `{"nftables":[{"chain":{"family":"ip","table":"filter","name":"INPUT","type":"filter","hook":"input","prio":0,"policy":"accept"}},` +
		`{"chain":{"family":"ip","table":"filter","name":"ts-input"}},` +
		`{"chain":{"family":"ip","table":"filter","name":"FORWARD","type":"filter","hook":"forward","prio":0,"policy":"accept"}},` +
		cgnatRule(verdict)
	if jumpFrom != "" {
		raw += `,{"rule":{"family":"ip","table":"filter","chain":"` + jumpFrom + `","expr":[{"goto":{"target":"ts-input"}}]}}`
	}
	rs, err := nftables.Decode([]byte(raw + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

func TestFindTailscaleInputHooksFindsAJumpFromABaseChainOnTheInputHook(t *testing.T) {
	got := FindTailscaleInputHooks(tsInputRuleset(t, "INPUT"))
	if len(got) != 1 || got[0].Chain != "INPUT" {
		t.Errorf("hooks = %v, want the chain INPUT", got)
	}
}

func TestFindTailscaleInputHooksIgnoresAJumpFromAChainOnAnotherHook(t *testing.T) {
	if got := FindTailscaleInputHooks(tsInputRuleset(t, "FORWARD")); len(got) != 0 {
		t.Errorf("hooks = %v, want none", got)
	}
}

func TestFindTailscaleInputHooksFindsNothingInTheModeNodivert(t *testing.T) {
	if got := FindTailscaleInputHooks(tsInputRuleset(t, "")); len(got) != 0 {
		t.Errorf("hooks = %v, want none", got)
	}
}

func TestFindTailscaleInputHooksFindsNothingWhenTsInputDropsNothing(t *testing.T) {
	if got := FindTailscaleInputHooks(tsInputRulesetWith(t, "INPUT", "return")); len(got) != 0 {
		t.Errorf("hooks = %v, want none for a chain that returns the traffic", got)
	}
}

func TestTheTailscaleHookRemediesNameTheNodeAttribute(t *testing.T) {
	for _, want := range []string{"--netfilter-mode=nodivert", "disable-linux-cgnat-drop-rule", "firewall_backend: iptables"} {
		if !strings.Contains(TailscaleHookRemedies, want) {
			t.Errorf("the remedies do not name %q", want)
		}
	}
}

func TestRefuseTailscaleInputHookNamesTheChainAndTheRemedies(t *testing.T) {
	err := RefuseTailscaleInputHook(tsInputRuleset(t, "INPUT"), true)
	if err == nil || !strings.Contains(err.Error(), "ts-input") || !strings.Contains(err.Error(), TailscaleHookRemedies) {
		t.Errorf("error = %v, want the chain and the remedies", err)
	}
	if err := RefuseTailscaleInputHook(tsInputRuleset(t, "INPUT"), false); err != nil {
		t.Errorf("error = %v, want nil without host access", err)
	}
}
