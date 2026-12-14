package namespaces

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"hydrascale/internal/execx"
)

// fakeRunner answers each command with the result that the test set for its command line.
// A command with no entry succeeds with no output.
type fakeRunner struct {
	mu      sync.Mutex
	results map[string]execx.Result
	calls   []string
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, line)
	res := f.results[line]
	return res.Output, res.Err
}

const twoRuleTable = `{"nftables":[{"table":{"family":"inet","name":"hydrascale"}},` +
	`{"rule":{"family":"inet","table":"hydrascale","chain":"prerouting","expr":[]}},` +
	`{"rule":{"family":"inet","table":"hydrascale","chain":"postrouting","expr":[]}}]}`

func TestThePlanListsTheNftCommandsOnTheNftablesBackend(t *testing.T) {
	plan, err := PlanRemoval("team-prod", "10.200.0.0/16", "/var/lib/hydrascale/state", "nftables")
	if err != nil {
		t.Fatalf("PlanRemoval: %v", err)
	}
	nsName := GetNamespaceName("team-prod")
	want := "ip netns exec " + nsName + " nft delete table inet hydrascale"
	if !slices.Contains(plan.Commands, want) {
		t.Errorf("the plan holds %q, want the command %q", plan.Commands, want)
	}
	for _, c := range plan.Commands {
		if strings.HasPrefix(c, "iptables ") || strings.HasPrefix(c, "ip6tables ") {
			t.Errorf("the plan of the nftables backend lists %q", c)
		}
	}
	if plan.RuleCount != 1 {
		t.Errorf("RuleCount = %d, want 1 for the one table of the namespace", plan.RuleCount)
	}
}

func TestRemoveNamespaceRulesDeletesTheNamespaceTableAndCountsItsRules(t *testing.T) {
	const nsName = "ns-team-prod"
	list := "ip netns exec " + nsName + " nft -j list table inet hydrascale"
	f := &fakeRunner{results: map[string]execx.Result{list: {Output: []byte(twoRuleTable)}}}
	m := &RealManager{Runner: f}

	n, err := m.RemoveNamespaceRules("nftables", nsName, "10.200.0.0/16")
	if err != nil {
		t.Fatalf("RemoveNamespaceRules: %v", err)
	}
	if n != 2 {
		t.Errorf("removed %d rules, want 2", n)
	}
	if !slices.Contains(f.calls, "ip netns exec "+nsName+" nft delete table inet hydrascale") {
		t.Errorf("the table of the namespace stays: %v", f.calls)
	}
}

func TestRemoveNamespaceRulesTreatsAnAbsentNamespaceTableAsSuccess(t *testing.T) {
	const nsName = "ns-team-prod"
	list := "ip netns exec " + nsName + " nft -j list table inet hydrascale"
	f := &fakeRunner{results: map[string]execx.Result{list: {
		Output: []byte("Error: No such file or directory\n"), Err: errors.New("exit status 1")}}}
	m := &RealManager{Runner: f}

	n, err := m.RemoveNamespaceRules("nftables", nsName, "10.200.0.0/16")
	if err != nil || n != 0 {
		t.Fatalf("RemoveNamespaceRules = %d, %v, want 0 and no error", n, err)
	}
	if len(f.calls) != 1 {
		t.Errorf("ran %v, want the read alone", f.calls)
	}
}

func TestRemoveNamespaceRulesRemovesTheIptablesRulesAndCollectsEveryFailure(t *testing.T) {
	const nsName, infraSubnet = "ns-team-prod", "10.200.0.0/16"
	hostVeth, _ := VethNames(nsName)
	// The first host delete fails, and the second reports an absent rule. The removal
	// must continue and count the rules that it deleted.
	f := &fakeRunner{results: map[string]execx.Result{
		"iptables -w -D FORWARD -i " + hostVeth + " -j ACCEPT":                                      broken,
		"iptables -w -D FORWARD -o " + hostVeth + " -m state --state RELATED,ESTABLISHED -j ACCEPT": absent,
	}}
	// The namespace holds no published port, so the read of PREROUTING returns no rule.
	m := &RealManager{Runner: f}

	n, err := m.RemoveNamespaceRules("iptables", nsName, infraSubnet)
	if err == nil || !strings.Contains(err.Error(), "Permission denied") {
		t.Fatalf("RemoveNamespaceRules error = %v, want the failed delete", err)
	}
	// Two host nat deletes, two ip6tables deletes, and three namespace deletes succeed.
	if want := 7; n != want {
		t.Errorf("removed %d rules, want %d", n, want)
	}
	for _, call := range f.calls {
		if strings.Contains(call, "iptables -D") || strings.Contains(call, "iptables -t nat -D") ||
			strings.Contains(call, "ip6tables -D") || strings.Contains(call, "ip6tables -t nat -D") {
			t.Errorf("the delete %q has no -w, so a held xtables lock fails it", call)
		}
	}
	last := f.calls[len(f.calls)-1]
	if !strings.Contains(last, "ip6tables") && !strings.Contains(last, "PREROUTING") {
		t.Errorf("the removal stopped at %q", last)
	}
}

func TestRemoveNamespaceRulesRefusesAnUnknownBackend(t *testing.T) {
	m := &RealManager{Runner: &fakeRunner{}}
	if _, err := m.RemoveNamespaceRules("pf", "ns-a", "10.200.0.0/16"); err == nil {
		t.Fatal("RemoveNamespaceRules returned no error for an unknown backend")
	}
}
