package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"hydrascale/internal/config"
	"hydrascale/internal/execx"
)

func TestCheckFirewallBackendRunsNoCommandForIptables(t *testing.T) {
	rec := execx.NewRecorder(t)
	cfg := &config.Config{}
	if err := checkFirewallBackend(context.Background(), cfg, rec); err != nil {
		t.Errorf("checkFirewallBackend = %v, want nil", err)
	}
	if calls := rec.Calls(); len(calls) != 0 {
		t.Errorf("calls = %v, want none", calls)
	}
}

func TestCheckFirewallBackendStopsOnAFailedPreflightCheck(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Err: errors.New("not found")}, "nft", "--version")
	err := checkFirewallBackend(context.Background(), &config.Config{FirewallBackend: "nftables"}, rec)
	if err == nil || !strings.Contains(err.Error(), "nft is missing") {
		t.Errorf("error = %v, want the missing nft named", err)
	}
}

// scriptPassingPreflight scripts the two commands of the preflight check.
func scriptPassingPreflight(rec *execx.Recorder) {
	rec.Script(execx.Result{Output: []byte("nftables v1.0.9 (Old Doc Yak #3)\n")}, "nft", "--version")
	rec.Script(execx.Result{}, "nft", "-c", "-f", "-")
}

// rulesetWithChain returns the output of `nft -j list ruleset` for one base chain.
func rulesetWithChain(family, table, name, hook, policy string) execx.Result {
	return execx.Result{Output: []byte(`{"nftables":[{"table":{"family":"` + family + `","name":"` + table + `"}},` +
		`{"chain":{"family":"` + family + `","table":"` + table + `","name":"` + name + `","type":"filter","hook":"` + hook + `","prio":0,"policy":"` + policy + `"}}]}`)}
}

func checkWithRuleset(t *testing.T, ruleset execx.Result) error {
	t.Helper()
	rec := execx.NewRecorder(t)
	scriptPassingPreflight(rec)
	rec.Script(ruleset, "nft", "-j", "list", "ruleset")
	return checkFirewallBackend(context.Background(), &config.Config{FirewallBackend: "nftables"}, rec)
}

func TestCheckFirewallBackendRefusesAForwardChainWithPolicyDropAndNamesTheRemedies(t *testing.T) {
	err := checkWithRuleset(t, rulesetWithChain("ip", "filter", "FORWARD", "forward", "drop"))
	if err == nil {
		t.Fatal("checkFirewallBackend = nil, want a refusal")
	}
	for _, want := range []string{"ip filter FORWARD", "firewall-backend to nftables", "firewall_backend: iptables"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

func TestCheckFirewallBackendStartsWhenTheForwardChainAccepts(t *testing.T) {
	if err := checkWithRuleset(t, rulesetWithChain("ip", "filter", "FORWARD", "forward", "accept")); err != nil {
		t.Errorf("checkFirewallBackend = %v, want nil", err)
	}
}

func TestCheckFirewallBackendStartsWhenOnlyTheInputChainDrops(t *testing.T) {
	if err := checkWithRuleset(t, rulesetWithChain("ip", "filter", "INPUT", "input", "drop")); err != nil {
		t.Errorf("checkFirewallBackend = %v, want nil", err)
	}
}

func TestCheckFirewallBackendIgnoresTheTableOfTheDaemon(t *testing.T) {
	if err := checkWithRuleset(t, rulesetWithChain("inet", "hydrascale", "forward", "forward", "drop")); err != nil {
		t.Errorf("checkFirewallBackend = %v, want nil", err)
	}
}

func TestCheckFirewallBackendRefusesWhenItCannotReadTheRuleset(t *testing.T) {
	err := checkWithRuleset(t, execx.Result{Err: errors.New("exit status 1"), Output: []byte("Error: Operation not permitted")})
	if err == nil {
		t.Error("checkFirewallBackend = nil, want a refusal for an unreadable ruleset")
	}
}

func TestPreflightProgramsFollowTheBackend(t *testing.T) {
	ipt := preflightPrograms(config.BackendIptables)
	nft := preflightPrograms(config.BackendNftables)
	if !slices.Contains(ipt, "iptables") || slices.Contains(ipt, "nft") {
		t.Errorf("iptables backend programs = %v, want iptables and no nft", ipt)
	}
	if !slices.Contains(nft, "nft") || slices.Contains(nft, "iptables") {
		t.Errorf("nftables backend programs = %v, want nft and no iptables", nft)
	}
	for _, p := range []string{"tailscale", "tailscaled", "ip"} {
		if !slices.Contains(ipt, p) || !slices.Contains(nft, p) {
			t.Errorf("a backend list lacks %s", p)
		}
	}
}

// tsInputRuleset returns the output of `nft -j list ruleset` for a host with the table
// ip filter. withJump selects whether the base chain INPUT jumps to ts-input, which is the
// netfilter mode on of the host tailscaled. Without the jump, the table holds the chain
// ts-input and nothing uses it, as in the mode nodivert.
func tsInputRuleset(withJump bool) execx.Result {
	jump := ""
	if withJump {
		jump = `,{"rule":{"family":"ip","table":"filter","chain":"INPUT","handle":9,"expr":[{"counter":{"packets":1,"bytes":2}},{"jump":{"target":"ts-input"}}]}}`
	}
	return execx.Result{Output: []byte(`{"nftables":[{"table":{"family":"ip","name":"filter"}},` +
		`{"chain":{"family":"ip","table":"filter","name":"INPUT","type":"filter","hook":"input","prio":0,"policy":"accept"}},` +
		`{"chain":{"family":"ip","table":"filter","name":"ts-input"}},` +
		`{"rule":{"family":"ip","table":"filter","chain":"ts-input","handle":8,"expr":[{"drop":null}]}}` + jump + `]}`)}
}

func hostAccessConfig(hostAccess bool) *config.Config {
	return &config.Config{FirewallBackend: "nftables", HostAccess: hostAccess, Tailnets: []config.Tailnet{{ID: "alpha"}}}
}

func checkHookWith(t *testing.T, ruleset execx.Result, cfg *config.Config) error {
	t.Helper()
	rec := execx.NewRecorder(t)
	scriptPassingPreflight(rec)
	rec.Script(ruleset, "nft", "-j", "list", "ruleset")
	return checkFirewallBackend(context.Background(), cfg, rec)
}

func TestCheckFirewallBackendRefusesAHookOfTsInputWhenAHostAccessTailnetExists(t *testing.T) {
	err := checkHookWith(t, tsInputRuleset(true), hostAccessConfig(true))
	if err == nil {
		t.Fatal("checkFirewallBackend = nil, want a refusal")
	}
	for _, want := range []string{"ip filter INPUT", "ts-input", "--netfilter-mode=nodivert", "firewall_backend: iptables"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

func TestCheckFirewallBackendStartsWithAHookOfTsInputWhenNoTailnetHasHostAccess(t *testing.T) {
	if err := checkHookWith(t, tsInputRuleset(true), hostAccessConfig(false)); err != nil {
		t.Errorf("checkFirewallBackend = %v, want nil", err)
	}
}

func TestCheckFirewallBackendStartsWhenTsInputExistsAndNoBaseChainJumpsToIt(t *testing.T) {
	if err := checkHookWith(t, tsInputRuleset(false), hostAccessConfig(true)); err != nil {
		t.Errorf("checkFirewallBackend = %v, want nil", err)
	}
}

func TestCheckFirewallBackendHonoursTheHostAccessOverrideOfATailnet(t *testing.T) {
	on := true
	cfg := hostAccessConfig(false)
	cfg.Tailnets[0].HostAccess = &on
	if err := checkHookWith(t, tsInputRuleset(true), cfg); err == nil {
		t.Error("checkFirewallBackend = nil, want a refusal for a tailnet with host_access: true")
	}
}

func TestCheckFirewallBackendReportsTheForwardDropAndTheTsInputHookInOneRefusal(t *testing.T) {
	ruleset := execx.Result{Output: []byte(`{"nftables":[{"table":{"family":"ip","name":"filter"}},` +
		`{"chain":{"family":"ip","table":"filter","name":"FORWARD","type":"filter","hook":"forward","prio":0,"policy":"drop"}},` +
		`{"chain":{"family":"ip","table":"filter","name":"INPUT","type":"filter","hook":"input","prio":0,"policy":"accept"}},` +
		`{"chain":{"family":"ip","table":"filter","name":"ts-input"}},` +
		`{"rule":{"family":"ip","table":"filter","chain":"ts-input","handle":8,"expr":[{"drop":null}]}},` +
		`{"rule":{"family":"ip","table":"filter","chain":"INPUT","handle":9,"expr":[{"jump":{"target":"ts-input"}}]}}]}`)}
	err := checkHookWith(t, ruleset, hostAccessConfig(true))
	if err == nil {
		t.Fatal("checkFirewallBackend = nil, want a refusal")
	}
	for _, want := range []string{"ip filter FORWARD", "ip filter INPUT", "--netfilter-mode=nodivert", "firewall-backend"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
	if got := exitCode(err); got != 78 {
		t.Errorf("exitCode = %d, want 78", got)
	}
}
