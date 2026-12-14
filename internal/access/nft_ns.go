package access

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strings"

	"hydrascale/internal/nftables"
)

// The chains of the table that each namespace holds (FR-nft-16).
const (
	NftNsChainPrerouting  = "prerouting"
	NftNsChainPostrouting = "postrouting"
)

// nftMagicDNS is the address of the DNS proxy of tailscaled inside a namespace.
const nftMagicDNS = "100.100.100.100:53"

// NftNamespaceTopology holds the facts that CompileNftNamespace needs for one namespace.
type NftNamespaceTopology struct {
	// Veth is the namespace side veth device. The two DNS rules match it.
	Veth string
	// Source is the /30 network of the veth pair, in CIDR form. The masquerade rule
	// matches it.
	Source string
	// HostAddress is the IPv4 address of the host side veth device, without a prefix length.
	HostAddress string
	// HostAddress6 is the IPv6 address of the host side veth device. It is empty when the
	// namespace holds no IPv6 path, and the compiler then writes no IPv6 published port rule.
	HostAddress6 string
	// Publish holds the published ports of the tailnet.
	Publish []PublishedPort
}

// NftNamespaceCompiled holds the rules of the two NAT chains of the table of a namespace,
// without the marker rule.
type NftNamespaceCompiled struct {
	Prerouting  []string
	Postrouting []string
}

// CompileNftNamespace returns the NAT rules of the table inet hydrascale of one namespace
// (FR-nft-37 to FR-nft-39). It is pure: the same input always produces the same output.
// CompileNftNamespace returns an error when the source is not a CIDR network, when the device name holds a
// character outside the set that checkNftName allows, or when an address is not an IP address.
func CompileNftNamespace(topo NftNamespaceTopology) (NftNamespaceCompiled, error) {
	_, ipnet, err := net.ParseCIDR(topo.Source)
	if err != nil {
		return NftNamespaceCompiled{}, fmt.Errorf("invalid network %q: %w", topo.Source, err)
	}
	if err := checkNftName("namespace veth device", topo.Veth); err != nil {
		return NftNamespaceCompiled{}, err
	}
	if len(topo.Publish) > 0 {
		if err := checkNftAddress("host address", topo.HostAddress); err != nil {
			return NftNamespaceCompiled{}, err
		}
		if topo.HostAddress6 != "" {
			if err := checkNftAddress("host IPv6 address", topo.HostAddress6); err != nil {
				return NftNamespaceCompiled{}, err
			}
		}
	}
	var c NftNamespaceCompiled
	c.Postrouting = append(c.Postrouting, fmt.Sprintf("ip saddr %s oifname %s masquerade", ipnet, quote("tailscale0")))
	for _, protocol := range []string{"udp", "tcp"} {
		c.Prerouting = append(c.Prerouting, fmt.Sprintf("iifname %s %s dport 53 dnat ip to %s", quote(topo.Veth), protocol, nftMagicDNS))
	}
	for _, p := range topo.Publish {
		c.Prerouting = append(c.Prerouting, fmt.Sprintf("iifname %s %s dport %d dnat ip to %s:%d",
			quote("tailscale0"), p.Protocol, p.Number, topo.HostAddress, p.Number))
		if topo.HostAddress6 != "" {
			c.Prerouting = append(c.Prerouting, fmt.Sprintf("iifname %s %s dport %d dnat ip6 to [%s]:%d",
				quote("tailscale0"), p.Protocol, p.Number, topo.HostAddress6, p.Number))
		}
	}
	return c, nil
}

// Fingerprint returns a value that changes when any rule changes.
func (c NftNamespaceCompiled) Fingerprint() string {
	sum := sha256.New()
	for _, rules := range [][]string{c.Prerouting, c.Postrouting} {
		for _, rule := range rules {
			sum.Write([]byte(rule))
			sum.Write([]byte{'\n'})
		}
		sum.Write([]byte{0})
	}
	return hex.EncodeToString(sum.Sum(nil))[:16]
}

// Script returns the text that `nft -f -` reads for the table of a namespace. The text
// has the shape of NftCompiled.Script: one transaction that flushes the table and writes
// each chain with its marker rule.
func (c NftNamespaceCompiled) Script() string {
	var b strings.Builder
	fmt.Fprintf(&b, "add table %s %s\n", NftFamily, NftTable)
	fmt.Fprintf(&b, "flush table %s %s\n", NftFamily, NftTable)
	mark := markerPrefix + c.Fingerprint()
	for _, chain := range []struct {
		name, hook, priority string
		rules                []string
	}{
		{NftNsChainPrerouting, "prerouting", "dstnat", c.Prerouting},
		{NftNsChainPostrouting, "postrouting", "srcnat", c.Postrouting},
	} {
		fmt.Fprintf(&b, "add chain %s %s %s { type nat hook %s priority %s; policy accept; }\n",
			NftFamily, NftTable, chain.name, chain.hook, chain.priority)
		fmt.Fprintf(&b, "add rule %s %s %s counter comment \"%s\"\n", NftFamily, NftTable, chain.name, mark)
		for _, rule := range chain.rules {
			fmt.Fprintf(&b, "add rule %s %s %s %s\n", NftFamily, NftTable, chain.name, rule)
		}
	}
	return b.String()
}

// ApplyNftNamespace makes the table of a namespace hold the compiled rules, and it
// reports whether it wrote the table. runner runs each nft command inside the namespace.
// ApplyNftNamespace writes only when a chain is absent or holds another fingerprint, so
// a tick on an unchanged namespace costs one read. A published port that the compiled
// rules no longer name leaves the table with the next write (FR-nft-41).
// ApplyNftNamespace returns an error when a command fails.
func ApplyNftNamespace(ctx context.Context, runner CommandRunner, c NftNamespaceCompiled) (bool, error) {
	want := c.Fingerprint()
	live := map[string]string{}
	_, rs, err := nftables.ListTable(ctx, runner, NftFamily, NftTable)
	if err != nil && !errors.Is(err, nftables.ErrNoTable) {
		return false, err
	}
	for _, rule := range rs.Rules {
		if mark, ok := cutMarker(rule.Comment); ok {
			live[rule.Chain] = mark
		}
	}
	if live[NftNsChainPrerouting] == want && live[NftNsChainPostrouting] == want {
		return false, nil
	}
	if err := nftables.Apply(ctx, runner, c.Script()); err != nil {
		return false, err
	}
	return true, nil
}
