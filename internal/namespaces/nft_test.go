package namespaces

import (
	"errors"
	"strings"
	"testing"

	"hydrascale/internal/execx"
)

var nsNftList = []string{"netns", "exec", publishNS, "nft", "-j", "list", "table", "inet", "hydrascale"}
var nsNftApply = []string{"netns", "exec", publishNS, "nft", "-f", "-"}

var nsNoTable = execx.Result{
	Output: []byte("Error: No such file or directory\nlist table inet hydrascale\n"),
	Err:    errors.New("exit status 1"),
}

// nftFixture returns a Recorder and a Manager with the backend nftables. The Recorder
// scripts the forwarding sysctl and the empty table.
func nftFixture(t *testing.T) (*execx.Recorder, *RealManager) {
	t.Helper()
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{}, "ip", "netns", "exec", publishNS, "sysctl", "-w", "net.ipv4.ip_forward=1")
	rec.Script(nsNoTable, "ip", nsNftList...)
	rec.Script(execx.Result{}, "ip", nsNftApply...)
	return rec, &RealManager{Runner: rec, FirewallBackend: "nftables"}
}

// writtenScript returns the table text that the manager sent to nft inside the namespace.
func writtenScript(t *testing.T, rec *execx.Recorder) string {
	t.Helper()
	for _, c := range rec.Calls() {
		if len(c.Stdin) > 0 {
			return string(c.Stdin)
		}
	}
	t.Fatal("no command sent a table to nft")
	return ""
}

func TestNftHostAccessWritesTheMasqueradeAndTheDNSRulesOfTheNamespace(t *testing.T) {
	rec, m := nftFixture(t)
	if err := m.SetupHostAccess(publishNS, publishIndex, publishSubnet, nil, false); err != nil {
		t.Fatalf("SetupHostAccess: %v", err)
	}
	script := writtenScript(t, rec)
	_, nsVeth := VethNames(publishNS)
	for _, want := range []string{
		"add rule inet hydrascale postrouting ip saddr 10.200.0.0/30 oifname \"tailscale0\" masquerade\n",
		"add rule inet hydrascale prerouting iifname \"" + nsVeth + "\" udp dport 53 dnat ip to 100.100.100.100:53\n",
		"add rule inet hydrascale prerouting iifname \"" + nsVeth + "\" tcp dport 53 dnat ip to 100.100.100.100:53\n",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("the table holds no %q:\n%s", want, script)
		}
	}
}

func TestNftHostAccessWritesAPublishedPortForBothFamilies(t *testing.T) {
	rec, m := nftFixture(t)
	if err := m.SetupHostAccess(publishNS, publishIndex, publishSubnet, []string{"tcp/22"}, true); err != nil {
		t.Fatalf("SetupHostAccess: %v", err)
	}
	script := writtenScript(t, rec)
	for _, want := range []string{
		`prerouting iifname "tailscale0" tcp dport 22 dnat ip to 10.200.0.1:22`,
		`prerouting iifname "tailscale0" tcp dport 22 dnat ip6 to [fd5c:9a3e:7b10:1::1]:22`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("the table holds no %q:\n%s", want, script)
		}
	}
}

func TestNftHostAccessWritesNoIPv6PublishedPortWhenTheNamespaceHoldsNoIPv6Path(t *testing.T) {
	rec, m := nftFixture(t)
	if err := m.SetupHostAccess(publishNS, publishIndex, publishSubnet, []string{"tcp/22"}, false); err != nil {
		t.Fatalf("SetupHostAccess: %v", err)
	}
	if script := writtenScript(t, rec); strings.Contains(script, "dnat ip6") {
		t.Errorf("the table holds an IPv6 rule:\n%s", script)
	}
}

func TestNftHostAccessRunsNoIptablesCommand(t *testing.T) {
	rec, m := nftFixture(t)
	if err := m.SetupHostAccess(publishNS, publishIndex, publishSubnet, []string{"tcp/22"}, true); err != nil {
		t.Fatalf("SetupHostAccess: %v", err)
	}
	for _, c := range rec.Calls() {
		if strings.Contains(c.String(), "iptables") || strings.Contains(c.String(), "ip6tables") {
			t.Errorf("an iptables command ran: %s", c)
		}
	}
}

// tableWithMarker returns the output of `nft -j list table` for a namespace table whose
// two chains hold the marker rule mark.
func tableWithMarker(mark string) execx.Result {
	rule := func(chain string) string {
		return `{"rule":{"family":"inet","table":"hydrascale","chain":"` + chain + `","handle":2,"comment":"hydrascale:` + mark + `","expr":[]}}`
	}
	return execx.Result{Output: []byte(`{"nftables":[{"table":{"family":"inet","name":"hydrascale","handle":1}},` +
		`{"chain":{"family":"inet","table":"hydrascale","name":"prerouting","type":"nat","hook":"prerouting","prio":-100,"policy":"accept"}},` +
		rule("prerouting") + `,` +
		`{"chain":{"family":"inet","table":"hydrascale","name":"postrouting","type":"nat","hook":"postrouting","prio":100,"policy":"accept"}},` +
		rule("postrouting") + `]}`)}
}

// markerOf returns the fingerprint in the first marker rule of a written table.
func markerOf(t *testing.T, script string) string {
	t.Helper()
	_, rest, ok := strings.Cut(script, `comment "hydrascale:`)
	if !ok {
		t.Fatalf("the table holds no marker rule:\n%s", script)
	}
	mark, _, _ := strings.Cut(rest, `"`)
	return mark
}

func TestNftHostAccessWritesNothingWhenTheTableMatches(t *testing.T) {
	rec, m := nftFixture(t)
	if err := m.SetupHostAccess(publishNS, publishIndex, publishSubnet, []string{"tcp/22"}, false); err != nil {
		t.Fatal(err)
	}
	mark := markerOf(t, writtenScript(t, rec))

	rec2 := execx.NewRecorder(t)
	rec2.Script(execx.Result{}, "ip", "netns", "exec", publishNS, "sysctl", "-w", "net.ipv4.ip_forward=1")
	rec2.Script(tableWithMarker(mark), "ip", nsNftList...)
	m2 := &RealManager{Runner: rec2, FirewallBackend: "nftables"}
	if err := m2.SetupHostAccess(publishNS, publishIndex, publishSubnet, []string{"tcp/22"}, false); err != nil {
		t.Fatal(err)
	}
	for _, c := range rec2.Calls() {
		if len(c.Stdin) > 0 {
			t.Errorf("a second sync of an unchanged table wrote it again:\n%s", c.Stdin)
		}
	}
}

func TestNftHostAccessRemovesAPublishedPortWithinOneTick(t *testing.T) {
	rec, m := nftFixture(t)
	if err := m.SetupHostAccess(publishNS, publishIndex, publishSubnet, []string{"tcp/22", "tcp/8080"}, false); err != nil {
		t.Fatal(err)
	}
	old := markerOf(t, writtenScript(t, rec))

	rec2 := execx.NewRecorder(t)
	rec2.Script(execx.Result{}, "ip", "netns", "exec", publishNS, "sysctl", "-w", "net.ipv4.ip_forward=1")
	rec2.Script(tableWithMarker(old), "ip", nsNftList...)
	rec2.Script(execx.Result{}, "ip", nsNftApply...)
	m2 := &RealManager{Runner: rec2, FirewallBackend: "nftables"}
	// The configuration no longer names tcp/8080.
	if err := m2.SetupHostAccess(publishNS, publishIndex, publishSubnet, []string{"tcp/22"}, false); err != nil {
		t.Fatal(err)
	}
	script := writtenScript(t, rec2)
	if strings.Contains(script, "8080") {
		t.Errorf("the table still holds the removed port:\n%s", script)
	}
	if !strings.Contains(script, "dport 22") {
		t.Errorf("the table lost the port that stays:\n%s", script)
	}
}

func TestNftHostAccessReturnsTheOutputOfAFailedTableWrite(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{}, "ip", "netns", "exec", publishNS, "sysctl", "-w", "net.ipv4.ip_forward=1")
	rec.Script(nsNoTable, "ip", nsNftList...)
	rec.Script(execx.Result{Output: []byte("Error: Could not process rule\n"), Err: errors.New("exit status 1")}, "ip", nsNftApply...)
	m := &RealManager{Runner: rec, FirewallBackend: "nftables"}
	err := m.SetupHostAccess(publishNS, publishIndex, publishSubnet, nil, false)
	if err == nil || !strings.Contains(err.Error(), "Could not process rule") {
		t.Errorf("SetupHostAccess = %v, want the output of nft", err)
	}
}

func TestNftHostAccessReportsAnInvalidPublishEntryAsAPublishedPortError(t *testing.T) {
	_, m := nftFixture(t)
	err := m.SetupHostAccess(publishNS, publishIndex, publishSubnet, []string{"tcp/22", "nonsense"}, false)
	if !errors.Is(err, ErrPublishedPorts) {
		t.Errorf("SetupHostAccess = %v, want an error that wraps ErrPublishedPorts", err)
	}
}

func TestNftForwardPathAndIPv6PathWriteNoIptablesRule(t *testing.T) {
	rec := execx.NewRecorder(t)
	m := &RealManager{Runner: rec, FirewallBackend: "nftables"}
	if written, err := m.EnsureForwardPath(publishNS, publishIndex, publishSubnet); err != nil || len(written) != 0 {
		t.Errorf("EnsureForwardPath = %v, %v; want nothing", written, err)
	}
	if len(rec.Calls()) != 0 {
		t.Errorf("EnsureForwardPath ran %v", rec.Calls())
	}
}

func TestNftTeardownVethRunsNoIptablesDelete(t *testing.T) {
	rec := execx.NewRecorder(t)
	hostVeth, _ := VethNames(publishNS)
	rec.Script(execx.Result{}, "ip", "link", "del", hostVeth)
	m := &RealManager{Runner: rec, FirewallBackend: "nftables"}
	if err := m.TeardownVeth(publishNS, publishSubnet); err != nil {
		t.Fatalf("TeardownVeth: %v", err)
	}
	for _, c := range rec.Calls() {
		if strings.Contains(c.Name, "iptables") {
			t.Errorf("an iptables command ran: %s", c)
		}
	}
}

func TestNftTeardownHostAccessDeletesTheTableOfTheNamespaceAndRunsNoIptables(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{}, "ip", "netns", "exec", publishNS, "sysctl", "-w", "net.ipv4.ip_forward=0")
	rec.Script(execx.Result{}, "ip", "netns", "exec", publishNS, "nft", "delete", "table", "inet", "hydrascale")
	m := &RealManager{Runner: rec, FirewallBackend: "nftables"}
	if err := m.TeardownHostAccess(publishNS, publishIndex, publishSubnet); err != nil {
		t.Fatalf("TeardownHostAccess: %v", err)
	}
	for _, c := range rec.Calls() {
		if strings.Contains(c.String(), "iptables") {
			t.Errorf("an iptables command ran: %s", c)
		}
	}
}
