package access

import (
	"context"
	"strings"
	"testing"

	"hydrascale/internal/execx"
)

func nsTopology() NftNamespaceTopology {
	return NftNamespaceTopology{
		Veth: "vn0a0a0a0a0a0a", Source: "10.200.0.2/30", HostAddress: "10.200.0.1",
		HostAddress6: "fd5c:9a3e:7b10:1::1",
		Publish:      []PublishedPort{{Protocol: "tcp", Number: 22}, {Protocol: "udp", Number: 53}},
	}
}

func TestCompileNftNamespaceWritesTheTableTextOfANamespace(t *testing.T) {
	c, err := CompileNftNamespace(nsTopology())
	if err != nil {
		t.Fatal(err)
	}
	want := `add table inet hydrascale
flush table inet hydrascale
add chain inet hydrascale prerouting { type nat hook prerouting priority dstnat; policy accept; }
add rule inet hydrascale prerouting counter comment "hydrascale:` + c.Fingerprint() + `"
add rule inet hydrascale prerouting iifname "vn0a0a0a0a0a0a" udp dport 53 dnat ip to 100.100.100.100:53
add rule inet hydrascale prerouting iifname "vn0a0a0a0a0a0a" tcp dport 53 dnat ip to 100.100.100.100:53
add rule inet hydrascale prerouting iifname "tailscale0" tcp dport 22 dnat ip to 10.200.0.1:22
add rule inet hydrascale prerouting iifname "tailscale0" tcp dport 22 dnat ip6 to [fd5c:9a3e:7b10:1::1]:22
add rule inet hydrascale prerouting iifname "tailscale0" udp dport 53 dnat ip to 10.200.0.1:53
add rule inet hydrascale prerouting iifname "tailscale0" udp dport 53 dnat ip6 to [fd5c:9a3e:7b10:1::1]:53
add chain inet hydrascale postrouting { type nat hook postrouting priority srcnat; policy accept; }
add rule inet hydrascale postrouting counter comment "hydrascale:` + c.Fingerprint() + `"
add rule inet hydrascale postrouting ip saddr 10.200.0.0/30 oifname "tailscale0" masquerade
`
	if got := c.Script(); got != want {
		t.Errorf("script =\n%s\nwant\n%s", got, want)
	}
}

func TestCompileNftNamespaceWritesNoIPv6RuleWithoutAnIPv6Address(t *testing.T) {
	topo := nsTopology()
	topo.HostAddress6 = ""
	c, err := CompileNftNamespace(topo)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(c.Script(), "ip6") {
		t.Errorf("the table holds an IPv6 rule:\n%s", c.Script())
	}
}

func TestCompileNftNamespaceChangesTheFingerprintWhenAPortLeaves(t *testing.T) {
	a, _ := CompileNftNamespace(nsTopology())
	topo := nsTopology()
	topo.Publish = topo.Publish[:1]
	b, _ := CompileNftNamespace(topo)
	if a.Fingerprint() == b.Fingerprint() {
		t.Error("the fingerprint ignores a removed published port")
	}
}

func TestCompileNftNamespaceRejectsASourceThatIsNotANetwork(t *testing.T) {
	topo := nsTopology()
	topo.Source = "10.200.0.2"
	if _, err := CompileNftNamespace(topo); err == nil {
		t.Error("CompileNftNamespace accepted a source with no prefix length")
	}
}

func TestApplyNftNamespaceWritesWhenTheTableIsAbsentAndNotWhenItMatches(t *testing.T) {
	c, _ := CompileNftNamespace(nsTopology())

	rec := execx.NewRecorder(t)
	rec.Script(absentTable, "nft", listTableArgs...)
	rec.Script(execx.Result{}, "nft", "-f", "-")
	wrote, err := ApplyNftNamespace(context.Background(), rec, c)
	if err != nil || !wrote {
		t.Fatalf("ApplyNftNamespace = %v, %v; want a write", wrote, err)
	}

	fp := c.Fingerprint()
	rec = execx.NewRecorder(t)
	rec.Script(tableJSON(fp, fp), "nft", listTableArgs...)
	wrote, err = ApplyNftNamespace(context.Background(), rec, c)
	if err != nil || wrote {
		t.Fatalf("ApplyNftNamespace = %v, %v; want no write", wrote, err)
	}
}

func TestCompileNftNamespaceRejectsTextThatNftReadsAsACommand(t *testing.T) {
	topo := nsTopology()
	topo.Veth = "vn\"\nflush ruleset"
	if _, err := CompileNftNamespace(topo); err == nil {
		t.Error("CompileNftNamespace accepted a device name with a quote")
	}
	topo = nsTopology()
	topo.HostAddress = "10.0.0.1\nflush ruleset"
	if _, err := CompileNftNamespace(topo); err == nil {
		t.Error("CompileNftNamespace accepted a host address that is text")
	}
}
