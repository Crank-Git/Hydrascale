package main

import (
	"testing"
	"time"

	"hydrascale/internal/config"
)

func TestTheCommandReconcilerFollowsTheFirewallBackendKey(t *testing.T) {
	cfg := &config.Config{FirewallBackend: "nftables", InfraSubnet: "10.200.0.0/16"}
	r, ns, dm := buildReconciler(cfg, cfg.InfraSubnet, time.Second, nil)
	if got := r.FirewallBackend(); got != "nftables" {
		t.Errorf("reconciler backend = %q, want nftables", got)
	}
	if ns.FirewallBackend != "nftables" {
		t.Errorf("namespace manager backend = %q, want nftables", ns.FirewallBackend)
	}
	if dm.FirewallBackend != "nftables" {
		t.Errorf("daemon manager backend = %q, want nftables", dm.FirewallBackend)
	}
}

func TestTheCommandReconcilerDefaultsToIptables(t *testing.T) {
	cfg := &config.Config{}
	r, ns, dm := buildReconciler(cfg, "", time.Second, nil)
	if r.FirewallBackend() != "iptables" || ns.FirewallBackend != "iptables" || dm.FirewallBackend != "iptables" {
		t.Errorf("backends = %q %q %q, want iptables", r.FirewallBackend(), ns.FirewallBackend, dm.FirewallBackend)
	}
}
