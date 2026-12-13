package reconciler

import (
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"hydrascale/internal/access"
	"hydrascale/internal/config"
	"hydrascale/internal/execx"
	"hydrascale/internal/namespaces"
)

// nftReconciler returns a Reconciler with the nftables backend and one running namespace.
func nftWriterReconciler(t *testing.T, body string, ns *mockNS) (*Reconciler, *fakeChainWriter) {
	t.Helper()
	cfgPath := writeAccessConfig(t, body, "alpha", "beta")
	r := New(cfgPath, ns, newMockDaemon(), newMockRouting(), time.Second, nil, "10.200.0.0/16",
		WithFirewallBackend(config.BackendNftables))
	w := &fakeChainWriter{}
	r.SetChainWriter(w)
	return r, w
}

func TestTheNftablesBackendWritesOneTablePerTickWithTheNftRules(t *testing.T) {
	r, w := nftWriterReconciler(t, "access:\n  rules:\n    - from: alpha\n      to: beta\n", newMockNS())

	if err := r.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if len(w.applied) != 1 || w.applied[0].Nft == nil {
		t.Fatalf("applied = %+v, want one compiled set that holds nftables rules", w.applied)
	}
	want := `iifname "` + device("alpha") + `" oifname "` + device("beta") + `" accept`
	if !contains(w.applied[0].Nft.Forward, want) {
		t.Errorf("the forward rules hold no %q:\n%s", want, strings.Join(w.applied[0].Nft.Forward, "\n"))
	}
	for _, e := range r.Events() {
		if e.Type == "access.jump_displaced" {
			t.Errorf("the nftables backend recorded %s", e.Type)
		}
	}
	if len(eventMessages(r, "access.written")) != 1 {
		t.Errorf("access.written events = %v, want one", eventMessages(r, "access.written"))
	}
}

func TestTheNftablesBackendRecordsAccessWriteFailedForAFailedWrite(t *testing.T) {
	r, w := nftWriterReconciler(t, "", newMockNS())
	w.err = errors.New("nft -f - failed")
	if err := r.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if got := eventMessages(r, "access.write_failed"); len(got) != 1 || !strings.Contains(got[0], "nft -f - failed") {
		t.Errorf("access.write_failed events = %v", got)
	}
}

func TestTheNftablesBackendWritesTheIPv6RulesIntoTheSameTable(t *testing.T) {
	r, w := nftWriterReconciler(t, "access:\n  rules:\n    - from: alpha\n      to: internet\n", newMockNS())
	r.ipv6 = &fakeIPv6Host{host: upstreamHost(true), log: &callLog{}}

	if err := r.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if len(w.applied) != 1 {
		t.Fatalf("the tick wrote %d times, want one write for both families", len(w.applied))
	}
	forward := strings.Join(w.applied[0].Nft.Forward, "\n")
	if !strings.Contains(forward, "ip6 daddr != { fc00::/7, fe80::/10, ::1/128, 2001:db8:1:2::/64 }") {
		t.Errorf("the forward rules hold no IPv6 internet rule:\n%s", forward)
	}
	if !strings.Contains(forward, `meta nfproto ipv6 iifname "enp1s0f0" oifname != "vh*" drop`) {
		t.Errorf("the forward rules hold no guard of the upstream device:\n%s", forward)
	}
}

func TestTheNftablesBackendCheckComparesTheNftRules(t *testing.T) {
	r, w := nftWriterReconciler(t, "", newMockNS())
	w.diffs = []string{"write chain forward: the host holds no chain or no marker rule"}
	diffs, err := r.AccessDiff()
	if err != nil || len(diffs) != 1 {
		t.Fatalf("AccessDiff = %v, %v", diffs, err)
	}
	if len(w.checked) != 1 || w.checked[0].Nft == nil {
		t.Errorf("Check received %+v, want a set that holds nftables rules", w.checked)
	}
}

func TestTheNftablesBackendDoesNotReapStaleRules(t *testing.T) {
	ns := newMockNS()
	ns.reapCount = 3
	r, _ := nftWriterReconciler(t, "", ns)
	r.reapStaleRules()
	if got := eventMessages(r, "rules.reaped"); len(got) != 0 {
		t.Errorf("rules.reaped events = %v, want none", got)
	}
}

func TestTheNftablesBackendRemovesLegacyRulesOnlyWhenIptablesIsInPath(t *testing.T) {
	ns := newMockNS()
	ns.legacy = 2
	r, _ := nftWriterReconciler(t, "", ns)

	r.lookPath = func(string) (string, error) { return "", errors.New("not found") }
	r.removeLegacyRules()
	if got := eventMessages(r, "rules.reaped"); len(got) != 0 {
		t.Errorf("a host with no iptables program recorded %v", got)
	}

	r.lookPath = func(string) (string, error) { return "/usr/sbin/iptables", nil }
	r.removeLegacyRules()
	if got := eventMessages(r, "rules.reaped"); len(got) != 1 {
		t.Errorf("rules.reaped events = %v, want one", got)
	}
}

func TestTheIptablesBackendStillReapsStaleRules(t *testing.T) {
	ns := newMockNS()
	ns.reapCount = 3
	cfgPath := writeAccessConfig(t, "", "alpha")
	r := newTestReconciler(cfgPath, ns, newMockDaemon(), newMockRouting())
	r.reapStaleRules()
	if got := eventMessages(r, "rules.reaped"); len(got) != 1 {
		t.Errorf("rules.reaped events = %v, want one", got)
	}
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func TestTheNftablesBackendRecordsNoJumpDisplacedOverSeveralTicks(t *testing.T) {
	r, w := nftWriterReconciler(t, "", newMockNS())
	// A displaced jump in the result must not reach the event log, because the table holds no jump rule.
	w.jumps = []access.Placement{{Parent: access.ParentForward, Position: 3, Above: []string{"DOCKER-USER"}}}
	for i := 0; i < 4; i++ {
		if err := r.Reconcile(); err != nil {
			t.Fatal(err)
		}
	}
	if got := eventMessages(r, "access.jump_displaced"); len(got) != 0 {
		t.Errorf("access.jump_displaced events = %v, want none", got)
	}
	if r.access6 != nil {
		t.Error("the nftables backend built the IPv6 iptables writer")
	}
}

func TestTheNftablesBackendBuildsTheNftWriterAndNoIptablesWriter(t *testing.T) {
	cfgPath := writeAccessConfig(t, "", "alpha")
	r := New(cfgPath, &namespaces.RealManager{}, newMockDaemon(), newMockRouting(), time.Second, nil, "10.200.0.0/16",
		WithFirewallBackend(config.BackendNftables))
	if _, ok := r.access.(*access.NftWriter); !ok || r.access6 != nil {
		t.Errorf("access = %T, access6 = %v; want the NftWriter and no IPv6 writer", r.access, r.access6)
	}
}

func TestTheNftablesBackendWritesTheNATRulesOfTheHostIntoTheTable(t *testing.T) {
	r, w := nftWriterReconciler(t, "", newMockNS())
	r.ipv6 = &fakeIPv6Host{host: upstreamHost(true), log: &callLog{}}

	if err := r.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if len(w.applied) != 1 {
		t.Fatalf("the tick wrote %d times, want one write", len(w.applied))
	}
	nft := w.applied[0].Nft
	index := namespaces.VethIndex(namespaces.GetNamespaceName("alpha"))
	_, source, _, _, _ := namespaces.VethIPs("10.200.0.0/16", index)
	_, ipnet, _ := net.ParseCIDR(source)
	if want := "ip saddr " + ipnet.String() + " masquerade"; !contains(nft.Postrouting, want) {
		t.Errorf("postrouting holds no %q: %v", want, nft.Postrouting)
	}
	_, _, _, prefix6 := namespaces.VethIPv6(index)
	if want := "ip6 saddr " + prefix6 + " masquerade"; !contains(nft.Postrouting, want) {
		t.Errorf("postrouting holds no %q: %v", want, nft.Postrouting)
	}
	if len(nft.Prerouting) != 4 {
		t.Errorf("prerouting holds %d rules, want the IPv4 and IPv6 listen rule of each of two tailnets: %v", len(nft.Prerouting), nft.Prerouting)
	}
}

func TestTheNftablesBackendRunsNoIptablesForwardPath(t *testing.T) {
	ns := newMockNS()
	r, _ := nftWriterReconciler(t, "", ns)

	if err := r.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if len(ns.pathNames) != 0 {
		t.Errorf("EnsureForwardPath ran for %v with the backend nftables, want none", ns.pathNames)
	}
}

func TestTheNftablesBackendWritesTheNamespaceTableThroughTheManager(t *testing.T) {
	rec := execx.NewRecorder(t)
	m := &namespaces.RealManager{Runner: rec, FirewallBackend: config.BackendNftables}
	r := New(writeAccessConfig(t, "", "alpha"), m, newMockDaemon(), newMockRouting(), time.Second, nil, "10.200.0.0/16",
		WithFirewallBackend(config.BackendNftables))
	_, nsVeth := namespaces.VethNames(namespaces.GetNamespaceName("alpha"))
	ns := namespaces.GetNamespaceName("alpha")
	rec.Script(execx.Result{}, "ip", "netns", "exec", ns, "sysctl", "-w", "net.ipv4.ip_forward=1")
	rec.Script(execx.Result{Output: []byte("Error: No such file or directory\n"), Err: errors.New("exit status 1")},
		"ip", "netns", "exec", ns, "nft", "-j", "list", "table", "inet", "hydrascale")
	rec.Script(execx.Result{}, "ip", "netns", "exec", ns, "nft", "-f", "-")

	index := namespaces.VethIndex(ns)
	if err := r.writeHostAccess("alpha", ns, index, nil); err != nil {
		t.Fatalf("writeHostAccess: %v", err)
	}
	var script string
	for _, c := range rec.Calls() {
		if len(c.Stdin) > 0 {
			script = string(c.Stdin)
		}
	}
	if !strings.Contains(script, `iifname "`+nsVeth+`" udp dport 53 dnat ip to 100.100.100.100:53`) {
		t.Errorf("the reconciler did not write the namespace table through the manager:\n%s", script)
	}
}
