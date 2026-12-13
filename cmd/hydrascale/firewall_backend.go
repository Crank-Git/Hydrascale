package main

import (
	"context"
	"fmt"

	"hydrascale/internal/config"
	"hydrascale/internal/nftables"
)

// checkFirewallBackend stops the start of the daemon when the key firewall_backend names a
// backend that the daemon cannot run.
// It runs no command for the iptables backend. For the nftables backend it runs the
// preflight check, and the daemon never falls back to iptables when the check fails.
// A check that passes still returns an error, because the nftables writer of issue #516 is
// not part of this build, and a daemon that starts without rules would leave the host open.
func checkFirewallBackend(ctx context.Context, cfg *config.Config, r nftables.Runner) error {
	if cfg.EffectiveFirewallBackend() != config.BackendNftables {
		return nil
	}
	if err := nftables.Preflight(ctx, r); err != nil {
		return fmt.Errorf("firewall_backend nftables: preflight check failed: %w", err)
	}
	return fmt.Errorf("firewall_backend nftables: the preflight check passed, but this build holds no nftables writer yet (issue #516); set firewall_backend: iptables or remove the key")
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
