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

func TestCheckFirewallBackendRefusesNftablesUntilTheNatRulesUseNft(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte("nftables v1.0.9 (Old Doc Yak #3)\n")}, "nft", "--version")
	rec.Script(execx.Result{}, "nft", "-c", "-f", "-")
	err := checkFirewallBackend(context.Background(), &config.Config{FirewallBackend: "nftables"}, rec)
	if err == nil || !strings.Contains(err.Error(), "#517") {
		t.Errorf("error = %v, want a refusal that names #517", err)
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
