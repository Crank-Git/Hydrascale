package main

import (
	"context"
	"fmt"

	"hydrascale/internal/access"
	"hydrascale/internal/config"
	"hydrascale/internal/nftables"
)

// checkFirewallBackend stops the start of the daemon when the key firewall_backend names a
// backend that the daemon cannot run.
// It runs no command for the iptables backend. For the nftables backend it runs the
// preflight check, and the daemon never falls back to iptables when the check fails.
// It then refuses to start while another table holds a base chain on the hook forward with
// the policy drop, because an accept in the table of the daemon cannot stop that drop. A
// drop on the hook input does not stop the start, and the reconciler reports it.
func checkFirewallBackend(ctx context.Context, cfg *config.Config, r nftables.Runner) error {
	if cfg.EffectiveFirewallBackend() != config.BackendNftables {
		return nil
	}
	if err := nftables.Preflight(ctx, r); err != nil {
		return fmt.Errorf("firewall_backend nftables: preflight check failed: %w", err)
	}
	return checkForeignForwardDrops(ctx, r)
}

// checkForeignForwardDrops reads the whole ruleset and returns an error that names each
// foreign drop on the hook forward and the remedies. It changes nothing on the host.
// It returns an error when the read fails, because a start that cannot read the ruleset
// cannot state that the host drops no tailnet traffic.
func checkForeignForwardDrops(ctx context.Context, r nftables.Runner) error {
	_, rs, err := nftables.ListRuleset(ctx, r)
	if err != nil {
		return fmt.Errorf("firewall_backend nftables: read the ruleset to find foreign drops: %w", err)
	}
	return access.RefuseForwardDrops(rs)
}

// preflightPrograms returns the programs that hydrascale init looks up in PATH.
// The iptables backend needs iptables, and the nftables backend needs nft and no iptables.
func preflightPrograms(backend string) []string {
	programs := []string{"tailscale", "tailscaled", "ip"}
	if backend == config.BackendNftables {
		return append(programs, "nft")
	}
	return append(programs, "iptables")
}
