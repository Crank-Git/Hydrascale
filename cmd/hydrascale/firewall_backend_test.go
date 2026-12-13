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
