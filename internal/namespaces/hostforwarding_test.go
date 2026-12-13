package namespaces

import (
	"errors"
	"testing"

	"hydrascale/internal/execx"
)

// Docker with its iptables backend sets net.ipv4.ip_forward to 1. Docker with its nftables
// backend does not, so the daemon must set the value itself. Issue #494 measured the
// failure: with the value 0, tailscaled reached no control server.
func TestEnsureHostForwardingSetsTheValueThatTheHostDoesNotHold(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte("0\n")}, "sysctl", "-n", "net.ipv4.ip_forward")
	rec.Script(execx.Result{}, "sysctl", "-w", "net.ipv4.ip_forward=1")

	m := &RealManager{Runner: rec}
	changed, err := m.EnsureHostForwarding()
	if err != nil {
		t.Fatalf("EnsureHostForwarding: %v", err)
	}
	if !changed {
		t.Error("EnsureHostForwarding reports no change, want a change")
	}
	if len(rec.Calls()) != 2 {
		t.Errorf("EnsureHostForwarding ran %d commands, want 2:\n%s", len(rec.Calls()), format(rec.Calls()))
	}
}

func TestEnsureHostForwardingWritesNothingWhenTheValueIsOne(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte("1\n")}, "sysctl", "-n", "net.ipv4.ip_forward")

	m := &RealManager{Runner: rec}
	changed, err := m.EnsureHostForwarding()
	if err != nil {
		t.Fatalf("EnsureHostForwarding: %v", err)
	}
	if changed {
		t.Error("EnsureHostForwarding reports a change, want none")
	}
	if len(rec.Calls()) != 1 {
		t.Errorf("EnsureHostForwarding ran %d commands, want 1:\n%s", len(rec.Calls()), format(rec.Calls()))
	}
}

func TestEnsureHostForwardingReturnsTheErrorOfAFailedWrite(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte("0\n")}, "sysctl", "-n", "net.ipv4.ip_forward")
	rec.Script(execx.Result{Err: errors.New("permission denied")}, "sysctl", "-w", "net.ipv4.ip_forward=1")

	m := &RealManager{Runner: rec}
	if _, err := m.EnsureHostForwarding(); err == nil {
		t.Fatal("EnsureHostForwarding returned no error for a failed write")
	}
}
