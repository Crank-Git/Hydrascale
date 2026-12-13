package main

import (
	"context"
	"errors"
	"fmt"

	"hydrascale/internal/access"
	"hydrascale/internal/config"
	"hydrascale/internal/nftables"
)

// exitConfig is the exit status of a start that the daemon refuses for a cause that the
// operator must fix. The value is EX_CONFIG of sysexits.h. The unit file lists it in
// RestartPreventExitStatus, so systemd does not restart the daemon every 5 seconds.
//
// Only a decided refusal exits with this status: an nft version below the minimum, a host
// with no nft program, a foreign drop on the hook forward, a hook of ts-input, and an
// invalid firewall_backend value. Any other failure exits with status 1, and systemd
// starts the daemon again.
const exitConfig = 78

// exitError carries the exit status that main passes to the shell.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }

// exitCode returns the exit status for err: the status that an exitError carries, and 1 for
// any other error.
func exitCode(err error) int {
	var ee *exitError
	if errors.As(err, &ee) {
		return ee.code
	}
	return 1
}

// configError maps the error of the configuration load to the error that serve returns.
// An invalid firewall_backend value is a decided refusal, so it exits with status 78. Any
// other load failure exits with status 1.
func configError(err error) error {
	err = fmt.Errorf("failed to load config: %w", err)
	var invalid *config.InvalidFirewallBackendError
	if errors.As(err, &invalid) {
		return &exitError{code: exitConfig, err: err}
	}
	return err
}

// checkFirewallBackend stops the start of the daemon when the key firewall_backend names a
// backend that the daemon cannot run.
// It runs no command for the iptables backend. For the nftables backend it runs the
// preflight check, and the daemon never falls back to iptables when the check fails.
// It then refuses to start while another table holds a base chain on the hook forward with
// the policy drop, because an accept in the table of the daemon cannot stop that drop. A
// drop on the hook input does not stop the start, and the reconciler reports it.
// A missing nft, an nft below the minimum version, a foreign forward drop, and a hook of
// ts-input exit with status 78 (exitConfig). Any other failure exits with status 1.
func checkFirewallBackend(ctx context.Context, cfg *config.Config, r nftables.Runner) error {
	if cfg.EffectiveFirewallBackend() != config.BackendNftables {
		return nil
	}
	if err := nftables.Preflight(ctx, r); err != nil {
		err = fmt.Errorf("firewall_backend nftables: preflight check failed: %w", err)
		if errors.Is(err, nftables.ErrNftMissing) || errors.Is(err, nftables.ErrNftTooOld) {
			return &exitError{code: exitConfig, err: err}
		}
		return err
	}
	return checkForeignForwardDrops(ctx, r, anyHostAccess(cfg))
}

// anyHostAccess reports whether at least one tailnet of cfg has host access.
func anyHostAccess(cfg *config.Config) bool {
	for _, tn := range cfg.Tailnets {
		if cfg.TailnetHostAccess(tn.ID) {
			return true
		}
	}
	return false
}

// checkForeignForwardDrops reads the whole ruleset and returns an error that names each
// foreign drop on the hook forward and the remedies. When hostAccess is true, it also
// refuses a hook of the chain ts-input of the host tailscaled on the hook input. It changes
// nothing on the host.
// It returns an error when the read fails, because a start that cannot read the ruleset
// cannot state that the host drops no tailnet traffic. A failed read is no decided
// refusal, so it exits with status 1.
func checkForeignForwardDrops(ctx context.Context, r nftables.Runner, hostAccess bool) error {
	_, rs, err := nftables.ListRuleset(ctx, r)
	if err != nil {
		return fmt.Errorf("firewall_backend nftables: read the ruleset to find foreign drops: %w", err)
	}
	// Both causes go into one refusal, so the operator fixes them in one pass.
	if err := errors.Join(access.RefuseForwardDrops(rs), access.RefuseTailscaleInputHook(rs, hostAccess)); err != nil {
		return &exitError{code: exitConfig, err: err}
	}
	return nil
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
