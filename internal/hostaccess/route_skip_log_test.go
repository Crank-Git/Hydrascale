package hostaccess

import (
	"context"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
)

// table52Runner answers `ip -6 route get <address>` with a table 52 answer for each
// address in hidden, and with a directly usable route for every other address.
type table52Runner struct {
	mu     sync.Mutex
	hidden map[string]bool
}

func (r *table52Runner) Run(_ context.Context, _ string, args ...string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	addr := args[len(args)-1]
	if r.hidden[addr] {
		return []byte(addr + " from :: dev tailscale0 table 52 src fd7a:115c:a1e0::1 metric 1024 pref medium\n"), nil
	}
	return []byte(addr + " via fe80::1 dev vh001 src fd7a:115c:a1e0::1 metric 1024 pref medium\n"), nil
}

func (r *table52Runner) setHidden(addrs ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hidden = make(map[string]bool)
	for _, a := range addrs {
		r.hidden[a] = true
	}
}

func routeSkipFixture(t *testing.T) (*Manager, *table52Runner, func() int) {
	t.Helper()
	var buf strings.Builder
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	run := &table52Runner{}
	m := NewManager("hosts", t.TempDir()+"/hosts", "10.200.0.0/16", 0)
	m.Runner = run
	count := func() int { return strings.Count(buf.String(), "routing table 52 answers") }
	return m, run, count
}

var routeSkipCandidates = []string{"fd7a:115c:a1e0::1", "fd7a:115c:a1e0::2", "fd7a:115c:a1e0::3"}

func TestLogsTheTable52SkipOnceWhileTheSetStaysTheSame(t *testing.T) {
	m, run, count := routeSkipFixture(t)
	run.setHidden(routeSkipCandidates[:2]...)
	for range 3 {
		m.filterWritableRoutes("corp", routeSkipCandidates, true)
	}
	if got := count(); got != 1 {
		t.Errorf("log lines after three ticks = %d, want 1", got)
	}
}

func TestLogsTheTable52SkipAgainWhenTheSetGainsAnAddress(t *testing.T) {
	m, run, count := routeSkipFixture(t)
	run.setHidden(routeSkipCandidates[:2]...)
	m.filterWritableRoutes("corp", routeSkipCandidates, true)
	run.setHidden(routeSkipCandidates...)
	m.filterWritableRoutes("corp", routeSkipCandidates, true)
	if got := count(); got != 2 {
		t.Errorf("log lines after the set grew = %d, want 2", got)
	}
}

func TestLogsTheTable52SkipAgainWhenTheSetReturnsAfterBeingEmpty(t *testing.T) {
	m, run, count := routeSkipFixture(t)
	run.setHidden(routeSkipCandidates[:2]...)
	m.filterWritableRoutes("corp", routeSkipCandidates, true)
	run.setHidden()
	m.filterWritableRoutes("corp", routeSkipCandidates, true)
	run.setHidden(routeSkipCandidates[:2]...)
	m.filterWritableRoutes("corp", routeSkipCandidates, true)
	if got := count(); got != 2 {
		t.Errorf("log lines after the set returned = %d, want 2", got)
	}
}

func TestTracksTheTable52SkipPerTailnetAndForgetsItOnTeardown(t *testing.T) {
	m, run, count := routeSkipFixture(t)
	run.setHidden(routeSkipCandidates[:2]...)
	m.filterWritableRoutes("corp", routeSkipCandidates, true)
	m.filterWritableRoutes("home", routeSkipCandidates, true)
	if got := count(); got != 2 {
		t.Fatalf("log lines for two tailnets = %d, want 2", got)
	}
	if err := m.Teardown("corp"); err != nil {
		t.Fatalf("Teardown: %v", err)
	}
	m.filterWritableRoutes("corp", routeSkipCandidates, true)
	m.filterWritableRoutes("home", routeSkipCandidates, true)
	if got := count(); got != 3 {
		t.Errorf("log lines after the teardown of corp = %d, want 3", got)
	}
}

func TestLogsTheTable52SkipOnceWhenTheOrderOfTheCandidatesChanges(t *testing.T) {
	m, run, count := routeSkipFixture(t)
	run.setHidden(routeSkipCandidates...)
	reversed := []string{routeSkipCandidates[2], routeSkipCandidates[0], routeSkipCandidates[1]}
	m.filterWritableRoutes("corp", routeSkipCandidates, true)
	m.filterWritableRoutes("corp", reversed, true)
	m.filterWritableRoutes("corp", routeSkipCandidates, true)
	if got := count(); got != 1 {
		t.Errorf("log lines after three ticks in changing order = %d, want 1", got)
	}
}
