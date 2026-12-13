package access

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"strconv"
	"strings"
)

// The names of the table that the nftables backend owns. The table holds the IPv4 rules
// and the IPv6 rules of one host, because the family inet holds both.
const (
	NftFamily       = "inet"
	NftTable        = "hydrascale"
	NftChainForward = "forward"
	NftChainInput   = "input"
)

// nftPriority is the priority of the two filter chains. Docker and iptables-nft write
// their filter chains at priority 0, so the chains of the daemon run first. FR-nft-15.
const nftPriority = -10

// nftDeviceMatch is the interface name that matches every namespace device.
const nftDeviceMatch = devicePrefix + "*"

// nftPrivateRanges holds the IPv4 ranges that the internet destination excludes. The list
// equals privateRanges, written as prefixes.
var nftPrivateRanges = []string{
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"169.254.0.0/16",
	"127.0.0.0/8",
}

// nftPrivateRangesIPv6 holds the IPv6 ranges that the internet destination excludes. The
// list equals privateRangesIPv6, written as prefixes.
var nftPrivateRangesIPv6 = []string{
	"fc00::/7",
	"fe80::/10",
	"::1/128",
}

// NftTopology holds the host facts that CompileNft needs. CompileNft takes them as an
// argument, so that it stays a pure function.
type NftTopology struct {
	// Devices maps a tailnet identifier to the host side veth device of its namespace.
	Devices map[string]string
	// DNSAddress is the address that the DNS forwarder listens on, in the form host:port.
	DNSAddress string
	// Ports maps a tailnet identifier to the UDP port of its tailscaled.
	Ports map[string]int
	// IPv6 holds the IPv6 facts of the host. It is nil when the daemon opens no IPv6
	// path, and the compiler then writes no IPv6 rule for the internet destination and no
	// guard.
	IPv6 *NftIPv6
}

// NftIPv6 holds the IPv6 facts that CompileNft needs, as TopologyIPv6 holds them for the
// iptables compiler.
type NftIPv6 struct {
	// HostPrefixes holds each global IPv6 prefix of the host local network, in CIDR form.
	HostPrefixes []string
	// GuardedUpstreams holds each upstream device that forwards only because the daemon set
	// force_forwarding on it.
	GuardedUpstreams []string
}

// NftCompiled holds the rules of the two filter chains of the table, one rule for each
// element and without the marker rule. The Writer adds the marker rule.
type NftCompiled struct {
	Forward []string
	Input   []string
}

// Fingerprint returns a value that changes when any rule of the compiled set changes.
// The value is stable, because CompileNft emits the rules in a fixed order.
func (c NftCompiled) Fingerprint() string {
	sum := sha256.New()
	for _, rules := range [][]string{c.Forward, c.Input} {
		for _, rule := range rules {
			sum.Write([]byte(rule))
			sum.Write([]byte{'\n'})
		}
		sum.Write([]byte{0})
	}
	return hex.EncodeToString(sum.Sum(nil))[:16]
}

// Script returns the text that `nft -f -` reads for the filter chains of the table.
// The text adds the table, flushes it, defines both chains, and writes the marker rule
// and then the rules of each chain. The kernel applies the whole text as one transaction.
func (c NftCompiled) Script() string {
	var b strings.Builder
	fmt.Fprintf(&b, "add table %s %s\n", NftFamily, NftTable)
	fmt.Fprintf(&b, "flush table %s %s\n", NftFamily, NftTable)
	mark := markerPrefix + c.Fingerprint()
	for _, chain := range []struct {
		name  string
		hook  string
		rules []string
	}{
		{NftChainForward, "forward", c.Forward},
		{NftChainInput, "input", c.Input},
	} {
		fmt.Fprintf(&b, "add chain %s %s %s { type filter hook %s priority %d; policy accept; }\n",
			NftFamily, NftTable, chain.name, chain.hook, nftPriority)
		// nft rejects a rule that holds a comment and no statement, so the marker rule
		// holds a counter. The counter gives the packet no verdict.
		fmt.Fprintf(&b, "add rule %s %s %s counter comment \"%s\"\n", NftFamily, NftTable, chain.name, mark)
		for _, rule := range chain.rules {
			fmt.Fprintf(&b, "add rule %s %s %s %s\n", NftFamily, NftTable, chain.name, rule)
		}
	}
	return b.String()
}

// CompileNft returns the rules of the two filter chains of the table inet hydrascale.
// set is the rule set, and topo holds the veth device of each tailnet, the DNS forwarder
// bind address, and the IPv6 facts. CompileNft is pure, as Compile is: the same input
// always produces the same output.
// CompileNft returns an error when a rule fails validation, when the topology names no
// device for a tailnet, when the DNS forwarder bind address is not an IPv4 address and a
// port, or when a host prefix is not a CIDR prefix.
func CompileNft(set RuleSet, topo NftTopology) (NftCompiled, error) {
	ids := sortedIDs(topo.Devices)
	if err := set.Validate(ids); err != nil {
		return NftCompiled{}, err
	}
	if _, err := TailForMode(set.Mode); err != nil {
		return NftCompiled{}, err
	}
	observe := set.EffectiveMode() == ModeObserve

	dnsHost, dnsPort, err := net.SplitHostPort(topo.DNSAddress)
	if err != nil {
		return NftCompiled{}, fmt.Errorf("invalid DNS forwarder bind address %q: %w", topo.DNSAddress, err)
	}
	if ip := net.ParseIP(dnsHost); ip == nil || ip.To4() == nil {
		return NftCompiled{}, fmt.Errorf("invalid DNS forwarder bind address %q: the nftables backend needs an IPv4 address", topo.DNSAddress)
	}

	v4Set := nftSet(nftPrivateRanges)
	var v6Set string
	if topo.IPv6 != nil {
		ranges := append([]string{}, nftPrivateRangesIPv6...)
		for _, prefix := range topo.IPv6.HostPrefixes {
			_, ipnet, err := net.ParseCIDR(prefix)
			if err != nil {
				return NftCompiled{}, fmt.Errorf("invalid host prefix %q: %w", prefix, err)
			}
			ranges = append(ranges, ipnet.String())
		}
		v6Set = nftSet(ranges)
	}

	var c NftCompiled

	// FR-nft-33: the guard sits before the rule that returns a packet that touches no
	// namespace device, because that rule would give the packet back to the policy.
	if topo.IPv6 != nil {
		for _, upstream := range topo.IPv6.GuardedUpstreams {
			c.Forward = append(c.Forward, fmt.Sprintf("meta nfproto ipv6 iifname %s oifname != %s drop", quote(upstream), quote(nftDeviceMatch)))
		}
	}
	// FR-nft-69: the policy accept of the chain keeps the traffic of containers and of the
	// subnet routes of the operator outside the table.
	c.Forward = append(c.Forward, fmt.Sprintf("iifname != %s oifname != %s return", quote(nftDeviceMatch), quote(nftDeviceMatch)))
	c.Forward = append(c.Forward, "ct state established,related accept")
	c.Input = append(c.Input, "ct state established,related accept")

	for _, id := range ids {
		port, ok := topo.Ports[id]
		if !ok {
			continue
		}
		// The ct status match limits the rule to a packet that the listen forward rule of
		// the host changed. See issue #404.
		c.Forward = append(c.Forward, fmt.Sprintf("oifname %s udp dport %d ct status dnat accept", quote(topo.Devices[id]), port))
	}

	// FR-access-14: a namespace reaches the DNS forwarder without a rule.
	for _, id := range ids {
		for _, protocol := range []string{"udp", "tcp"} {
			c.Input = append(c.Input, fmt.Sprintf("iifname %s ip daddr %s %s dport %s accept", quote(topo.Devices[id]), dnsHost, protocol, dnsPort))
		}
	}
	// Neighbour discovery is ICMPv6, so the closing drop would stop the solicitation for
	// the gateway of a namespace. ARP never enters this chain.
	for _, id := range ids {
		for _, kind := range []string{"nd-neighbor-solicit", "nd-neighbor-advert"} {
			c.Input = append(c.Input, fmt.Sprintf("iifname %s icmpv6 type %s accept", quote(topo.Devices[id]), kind))
		}
	}

	for _, rule := range set.Rules {
		if rule.From == Host {
			// The host originates this traffic on the output hook, which the daemon does not filter.
			continue
		}
		source, ok := topo.Devices[rule.From]
		if !ok {
			return NftCompiled{}, fmt.Errorf("rule %s: the topology names no device for the tailnet %q", rule, rule.From)
		}
		ports := nftPorts(rule.Ports)

		switch rule.To {
		case Host:
			for _, p := range ports {
				c.Input = append(c.Input, joinMatch(fmt.Sprintf("iifname %s", quote(source)), p, "accept"))
			}
		case Internet:
			base := fmt.Sprintf("iifname %s oifname != %s", quote(source), quote(nftDeviceMatch))
			for _, p := range ports {
				c.Forward = append(c.Forward, joinMatch(base+" ip daddr != "+v4Set, p, "accept"))
				if topo.IPv6 != nil {
					c.Forward = append(c.Forward, joinMatch(base+" ip6 daddr != "+v6Set, p, "accept"))
				}
			}
		default:
			destination, ok := topo.Devices[rule.To]
			if !ok {
				return NftCompiled{}, fmt.Errorf("rule %s: the topology names no device for the tailnet %q", rule, rule.To)
			}
			for _, p := range ports {
				c.Forward = append(c.Forward, joinMatch(fmt.Sprintf("iifname %s oifname %s", quote(source), quote(destination)), p, "accept"))
			}
		}
	}

	// FR-nft-28 and FR-nft-29. The observe tail accepts after it logs, as ObserveTail
	// explains.
	for _, match := range []string{"iifname " + quote(nftDeviceMatch), "oifname " + quote(nftDeviceMatch)} {
		c.Forward = append(c.Forward, nftTail(match, observe)...)
	}
	// The input chain carries the traffic of every host interface, therefore its tail names
	// the namespace devices only.
	c.Input = append(c.Input, nftTail("iifname "+quote(nftDeviceMatch), observe)...)

	return c, nil
}

// nftTail returns the rules that close a chain for the packets that match.
func nftTail(match string, observe bool) []string {
	if !observe {
		return []string{match + " drop"}
	}
	return []string{
		fmt.Sprintf("%s limit rate %s log prefix %s", match, logLimit, quote(LogPrefix)),
		match + " accept",
	}
}

// nftPorts returns one match for each port entry, or one empty match when the list is
// empty. An empty port list allows every port and every protocol (FR-access-9).
func nftPorts(entries []string) []string {
	if len(entries) == 0 {
		return []string{""}
	}
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		// Validate already accepted every entry, so the parse cannot fail here.
		p, _ := parsePort(entry)
		dport := strconv.Itoa(p.low)
		if p.high != p.low {
			dport += "-" + strconv.Itoa(p.high)
		}
		out = append(out, p.protocol+" dport "+dport)
	}
	return out
}

// joinMatch returns one rule from a match, an optional port match, and a verdict.
func joinMatch(match, portMatch, verdict string) string {
	if portMatch == "" {
		return match + " " + verdict
	}
	return match + " " + portMatch + " " + verdict
}

// nftSet returns an anonymous set of prefixes.
func nftSet(prefixes []string) string {
	return "{ " + strings.Join(prefixes, ", ") + " }"
}

// quote returns the name in double quotes, as nft reads an interface name.
func quote(name string) string { return `"` + name + `"` }
