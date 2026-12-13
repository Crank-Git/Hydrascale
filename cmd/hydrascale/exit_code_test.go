package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"hydrascale/internal/config"
	"hydrascale/internal/execx"
	"hydrascale/internal/reconciler"
)

func TestExitCodeIs78ForARefusalAndOneForAnyOtherError(t *testing.T) {
	if got := exitCode(&exitError{code: exitConfig, err: errors.New("refused")}); got != 78 {
		t.Errorf("exitCode of a refusal = %d, want 78", got)
	}
	if got := exitCode(fmt.Errorf("wrapped: %w", &exitError{code: exitConfig, err: errors.New("refused")})); got != 78 {
		t.Errorf("exitCode of a wrapped refusal = %d, want 78", got)
	}
	if got := exitCode(errors.New("other")); got != 1 {
		t.Errorf("exitCode of another error = %d, want 1", got)
	}
}

func TestAFailedPreflightCheckExitsWith78(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Err: errors.New("not found")}, "nft", "--version")
	err := checkFirewallBackend(context.Background(), &config.Config{FirewallBackend: "nftables"}, rec)
	if got := exitCode(err); got != 78 {
		t.Errorf("exitCode = %d, want 78 (error %v)", got, err)
	}
}

func TestAForeignDropRefusalExitsWith78(t *testing.T) {
	err := checkWithRuleset(t, rulesetWithChain("ip", "filter", "forward", "forward", "drop"))
	if got := exitCode(err); got != 78 {
		t.Errorf("exitCode = %d, want 78 (error %v)", got, err)
	}
}

func TestAFailedSwitchExitsWith78(t *testing.T) {
	err := loopError(&reconciler.SwitchError{Err: errors.New("write failed")})
	if got := exitCode(err); got != 78 {
		t.Errorf("exitCode = %d, want 78", got)
	}
	if got := exitCode(loopError(errors.New("other"))); got != 1 {
		t.Errorf("exitCode of another loop error = %d, want 1", got)
	}
}
