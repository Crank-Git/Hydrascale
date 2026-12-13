package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"testing"

	"hydrascale/internal/config"
	"hydrascale/internal/execx"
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

func TestAMissingNftExitsWith78(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Err: &exec.Error{Name: "nft", Err: exec.ErrNotFound}}, "nft", "--version")
	err := checkFirewallBackend(context.Background(), &config.Config{FirewallBackend: "nftables"}, rec)
	if got := exitCode(err); got != 78 {
		t.Errorf("exitCode = %d, want 78 (error %v)", got, err)
	}
}

func TestAnNftBelowTheMinimumVersionExitsWith78(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte("nftables v0.9.3 (Topsy)\n")}, "nft", "--version")
	err := checkFirewallBackend(context.Background(), &config.Config{FirewallBackend: "nftables"}, rec)
	if got := exitCode(err); got != 78 {
		t.Errorf("exitCode = %d, want 78 (error %v)", got, err)
	}
}

func TestAnNftThatFailsToRunExitsWith1(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Err: errors.New("signal: killed")}, "nft", "--version")
	err := checkFirewallBackend(context.Background(), &config.Config{FirewallBackend: "nftables"}, rec)
	if got := exitCode(err); err == nil || got != 1 {
		t.Errorf("exitCode = %d, want 1 (error %v)", got, err)
	}
}

func TestAKernelRefusalOfThePreflightTableExitsWith1(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte("nftables v1.0.9 (Old Doc Yak #3)\n")}, "nft", "--version")
	rec.Script(execx.Result{Output: []byte("Error: Operation not supported"), Err: errors.New("exit status 1")}, "nft", "-c", "-f", "-")
	err := checkFirewallBackend(context.Background(), &config.Config{FirewallBackend: "nftables"}, rec)
	if got := exitCode(err); err == nil || got != 1 {
		t.Errorf("exitCode = %d, want 1 (error %v)", got, err)
	}
}

func TestAForeignDropRefusalExitsWith78(t *testing.T) {
	err := checkWithRuleset(t, rulesetWithChain("ip", "filter", "forward", "forward", "drop"))
	if got := exitCode(err); got != 78 {
		t.Errorf("exitCode = %d, want 78 (error %v)", got, err)
	}
}

func TestATsInputHookRefusalExitsWith78(t *testing.T) {
	err := checkHookWith(t, tsInputRuleset(true), hostAccessConfig(true))
	if got := exitCode(err); got != 78 {
		t.Errorf("exitCode = %d, want 78 (error %v)", got, err)
	}
}

func TestAFailedReadOfTheRulesetExitsWith1(t *testing.T) {
	err := checkWithRuleset(t, execx.Result{Err: errors.New("exit status 1"), Output: []byte("Error: Operation not permitted")})
	if got := exitCode(err); err == nil || got != 1 {
		t.Errorf("exitCode = %d, want 1 (error %v)", got, err)
	}
}

func TestAnInvalidFirewallBackendValueExitsWith78(t *testing.T) {
	err := configError(config.ValidateFirewallBackend("pf"))
	if got := exitCode(err); got != 78 {
		t.Errorf("exitCode = %d, want 78 (error %v)", got, err)
	}
}

func TestAnotherConfigurationFailureExitsWith1(t *testing.T) {
	err := configError(errors.New("yaml: line 3: could not find expected ':'"))
	if got := exitCode(err); got != 1 {
		t.Errorf("exitCode = %d, want 1 (error %v)", got, err)
	}
}

func TestAnErrorOfTheLoopExitsWith1(t *testing.T) {
	// A failed switch, a failed read and a failed configuration load come from Loop as plain
	// errors, and a restart can repair each of them.
	if got := exitCode(fmt.Errorf("switch the firewall backend: %w", errors.New("write failed"))); got != 1 {
		t.Errorf("exitCode = %d, want 1", got)
	}
}
