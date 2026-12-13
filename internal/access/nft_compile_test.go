package access

import (
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func nftTestTopology() NftTopology {
	return NftTopology{
		Devices:    map[string]string{"alpha": "vh0a0a0a0a0a0a", "beta": "vh0b0b0b0b0b0b"},
		DNSAddress: "127.0.0.53:5354",
		Ports:      map[string]int{"alpha": 41642},
		NAT: map[string]NftNAT{
			"alpha": {Source: "10.200.0.2/30", Address: "10.200.0.2", Prefix6: "fd5c:9a3e:7b10:1::/64", Address6: "fd5c:9a3e:7b10:1::2"},
			"beta":  {Source: "10.200.0.6/30", Address: "10.200.0.6", Prefix6: "fd5c:9a3e:7b10:2::/64", Address6: "fd5c:9a3e:7b10:2::2"},
		},
	}
}

func mustNft(t *testing.T, set RuleSet, topo NftTopology) NftCompiled {
	t.Helper()
	c, err := CompileNft(set, topo)
	if err != nil {
		t.Fatalf("CompileNft: %v", err)
	}
	return c
}

func TestCompileNftWritesTheTableTextForTwoTailnets(t *testing.T) {
	set := RuleSet{Rules: []Rule{
		{From: "alpha", To: "beta", Ports: []string{"tcp/22", "udp/20-30"}},
		{From: "alpha", To: Host},
		{From: "beta", To: Internet},
	}}
	c := mustNft(t, set, nftTestTopology())
	want := `add table inet hydrascale
flush table inet hydrascale
add chain inet hydrascale forward { type filter hook forward priority -10; policy accept; }
add rule inet hydrascale forward counter comment "hydrascale:` + c.Fingerprint() + `"
add rule inet hydrascale forward iifname != "vh*" oifname != "vh*" return
add rule inet hydrascale forward ct state established,related accept
add rule inet hydrascale forward oifname "vh0a0a0a0a0a0a" udp dport 41642 ct status dnat accept
add rule inet hydrascale forward iifname "vh0a0a0a0a0a0a" oifname "vh0b0b0b0b0b0b" tcp dport 22 accept
add rule inet hydrascale forward iifname "vh0a0a0a0a0a0a" oifname "vh0b0b0b0b0b0b" udp dport 20-30 accept
add rule inet hydrascale forward iifname "vh0b0b0b0b0b0b" oifname != "vh*" ip daddr != { 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, 169.254.0.0/16, 127.0.0.0/8 } accept
add rule inet hydrascale forward iifname "vh*" drop
add rule inet hydrascale forward oifname "vh*" drop
add chain inet hydrascale input { type filter hook input priority -10; policy accept; }
add rule inet hydrascale input counter comment "hydrascale:` + c.Fingerprint() + `"
add rule inet hydrascale input ct state established,related accept
add rule inet hydrascale input iifname "vh0a0a0a0a0a0a" ip daddr 127.0.0.53 udp dport 5354 accept
add rule inet hydrascale input iifname "vh0a0a0a0a0a0a" ip daddr 127.0.0.53 tcp dport 5354 accept
add rule inet hydrascale input iifname "vh0b0b0b0b0b0b" ip daddr 127.0.0.53 udp dport 5354 accept
add rule inet hydrascale input iifname "vh0b0b0b0b0b0b" ip daddr 127.0.0.53 tcp dport 5354 accept
add rule inet hydrascale input iifname "vh0a0a0a0a0a0a" icmpv6 type nd-neighbor-solicit accept
add rule inet hydrascale input iifname "vh0a0a0a0a0a0a" icmpv6 type nd-neighbor-advert accept
add rule inet hydrascale input iifname "vh0b0b0b0b0b0b" icmpv6 type nd-neighbor-solicit accept
add rule inet hydrascale input iifname "vh0b0b0b0b0b0b" icmpv6 type nd-neighbor-advert accept
add rule inet hydrascale input iifname "vh0a0a0a0a0a0a" accept
add rule inet hydrascale input iifname "vh*" drop
add chain inet hydrascale prerouting { type nat hook prerouting priority dstnat; policy accept; }
add rule inet hydrascale prerouting counter comment "hydrascale:` + c.Fingerprint() + `"
add rule inet hydrascale prerouting iifname != "vh*" fib daddr type local udp dport 41642 dnat ip to 10.200.0.2:41642
add chain inet hydrascale postrouting { type nat hook postrouting priority srcnat; policy accept; }
add rule inet hydrascale postrouting counter comment "hydrascale:` + c.Fingerprint() + `"
add rule inet hydrascale postrouting ip saddr 10.200.0.0/30 masquerade
add rule inet hydrascale postrouting ip saddr 10.200.0.4/30 masquerade
`
	if got := c.Script(); got != want {
		t.Errorf("script =\n%s\nwant\n%s", got, want)
	}
}

func TestCompileNftWritesTheIPv6GuardBeforeTheReturnRule(t *testing.T) {
	topo := nftTestTopology()
	topo.IPv6 = &NftIPv6{HostPrefixes: []string{"2001:db8:1::/64"}, GuardedUpstreams: []string{"eth0"}}
	c := mustNft(t, RuleSet{Rules: []Rule{{From: "alpha", To: Internet, Ports: []string{"tcp/443"}}}}, topo)

	if want := `meta nfproto ipv6 iifname "eth0" oifname != "vh*" drop`; c.Forward[0] != want {
		t.Errorf("first forward rule = %q, want %q", c.Forward[0], want)
	}
	if want := `iifname != "vh*" oifname != "vh*" return`; c.Forward[1] != want {
		t.Errorf("second forward rule = %q, want %q", c.Forward[1], want)
	}
	wantV6 := `iifname "vh0a0a0a0a0a0a" oifname != "vh*" ip6 daddr != { fc00::/7, fe80::/10, ::1/128, 2001:db8:1::/64 } tcp dport 443 accept`
	if !contains(c.Forward, wantV6) {
		t.Errorf("forward rules hold no %q: %v", wantV6, c.Forward)
	}
}

func TestCompileNftWritesNoIPv6RuleWhenTheDaemonOpensNoIPv6Path(t *testing.T) {
	c := mustNft(t, RuleSet{Rules: []Rule{{From: "alpha", To: Internet}}}, nftTestTopology())
	for _, r := range c.Forward {
		if strings.Contains(r, "ip6 ") || strings.Contains(r, "nfproto") {
			t.Errorf("forward rule %q is an IPv6 rule", r)
		}
	}
}

func TestCompileNftObserveLogsAndAcceptsInsteadOfDropping(t *testing.T) {
	c := mustNft(t, RuleSet{Mode: ModeObserve}, nftTestTopology())
	want := []string{
		`iifname "vh*" limit rate 60/minute log prefix "hydrascale-would-deny: "`,
		`iifname "vh*" accept`,
		`oifname "vh*" limit rate 60/minute log prefix "hydrascale-would-deny: "`,
		`oifname "vh*" accept`,
	}
	got := c.Forward[len(c.Forward)-4:]
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("forward tail[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	for _, r := range append(append([]string{}, c.Forward...), c.Input...) {
		if strings.HasSuffix(r, " drop") && strings.Contains(r, `"vh*"`) {
			t.Errorf("observe mode holds the drop rule %q", r)
		}
	}
	if got := c.Input[len(c.Input)-1]; got != `iifname "vh*" accept` {
		t.Errorf("input tail ends with %q, want the accept of observe", got)
	}
}

func TestCompileNftFingerprintChangesWithARule(t *testing.T) {
	a := mustNft(t, RuleSet{}, nftTestTopology())
	b := mustNft(t, RuleSet{Rules: []Rule{{From: "alpha", To: "beta"}}}, nftTestTopology())
	again := mustNft(t, RuleSet{}, nftTestTopology())
	if a.Fingerprint() == b.Fingerprint() {
		t.Error("the fingerprint did not change when a rule changed")
	}
	if a.Fingerprint() != again.Fingerprint() {
		t.Error("the fingerprint changed for an unchanged rule set")
	}
}

func TestCompileNftRejectsInvalidInput(t *testing.T) {
	topo := nftTestTopology()
	if _, err := CompileNft(RuleSet{Rules: []Rule{{From: "gamma", To: Host}}}, topo); err == nil {
		t.Error("CompileNft accepted a rule that names an undeclared tailnet")
	}
	if _, err := CompileNft(RuleSet{Mode: "watch"}, topo); err == nil {
		t.Error("CompileNft accepted an unknown mode")
	}
	bad := topo
	bad.DNSAddress = "[::1]:53"
	if _, err := CompileNft(RuleSet{}, bad); err == nil {
		t.Error("CompileNft accepted an IPv6 DNS forwarder address")
	}
	bad = topo
	bad.IPv6 = &NftIPv6{HostPrefixes: []string{"nonsense"}}
	if _, err := CompileNft(RuleSet{}, bad); err == nil {
		t.Error("CompileNft accepted a host prefix that is no CIDR prefix")
	}
}

func TestCompileNftRejectsTextThatNftReadsAsACommand(t *testing.T) {
	cases := map[string]func(*NftTopology){
		"a port with a line break":        func(t *NftTopology) { t.DNSAddress = "127.0.0.1:53\nflush ruleset" },
		"a port above 65535":              func(t *NftTopology) { t.DNSAddress = "127.0.0.1:70000" },
		"a device name with a quote":      func(t *NftTopology) { t.Devices["alpha"] = `vh"; flush ruleset; "` },
		"a device name with a line break": func(t *NftTopology) { t.Devices["alpha"] = "vh\nflush ruleset" },
		"a guarded upstream with a quote": func(t *NftTopology) {
			t.IPv6 = &NftIPv6{GuardedUpstreams: []string{`eth0" drop`}}
		},
		"a NAT address that is text": func(t *NftTopology) {
			n := t.NAT["alpha"]
			n.Address = "1.2.3.4\nflush ruleset"
			t.NAT["alpha"] = n
		},
	}
	for name, mutate := range cases {
		topo := nftTestTopology()
		mutate(&topo)
		if _, err := CompileNft(RuleSet{}, topo); err == nil {
			t.Errorf("CompileNft accepted %s", name)
		}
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

// packet is one test packet. proto is "tcp", "udp", or "icmpv6". dnat marks a packet that
// the listen forward rule changed.
type packet struct {
	iif, oif string
	proto    string
	dport    int
	dst      string
	est      bool
	dnat     bool
	icmpType string
}

// verdict is the outcome of one chain for one packet. "pass" covers the policy accept
// and a return, which both leave the packet to the next chain.
type verdict struct {
	result string
	logged bool
}

// evalNft evaluates the rules of one chain of the compiled text, in order.
func evalNft(t *testing.T, rules []string, p packet) verdict {
	t.Helper()
	var v verdict
	for _, rule := range rules {
		matched, action := nftRuleMatches(t, rule, p)
		if !matched {
			continue
		}
		switch action {
		case "log":
			v.logged = true
		case "accept", "drop":
			v.result = action
			return v
		case "return", "":
			if action == "return" {
				v.result = "pass"
				return v
			}
		}
	}
	v.result = "pass"
	return v
}

// nftRuleMatches reads the tokens of one rule of the grammar that CompileNft writes.
func nftRuleMatches(t *testing.T, rule string, p packet) (bool, string) {
	t.Helper()
	tok := tokenize(rule)
	ok := true
	action := ""
	for i := 0; i < len(tok); i++ {
		switch tok[i] {
		case "iifname", "oifname":
			dev := p.iif
			if tok[i] == "oifname" {
				dev = p.oif
			}
			neg := tok[i+1] == "!="
			if neg {
				i++
			}
			ok = ok && (globMatch(strings.Trim(tok[i+1], `"`), dev) != neg)
			i++
		case "meta":
			// meta nfproto ipv6
			v6 := netip.MustParseAddr(p.dst).Is6()
			ok = ok && v6 == (tok[i+2] == "ipv6")
			i += 2
		case "ip", "ip6":
			// <ip|ip6> daddr [!=] { set } | addr
			addr := netip.MustParseAddr(p.dst)
			if (tok[i] == "ip") == addr.Is6() {
				ok = false
			}
			i++ // daddr
			neg := tok[i+1] == "!="
			if neg {
				i++
			}
			var in bool
			if tok[i+1] == "{" {
				j := i + 2
				for ; tok[j] != "}"; j++ {
					prefix, err := netip.ParsePrefix(strings.TrimSuffix(tok[j], ","))
					if err != nil {
						t.Fatalf("prefix %q: %v", tok[j], err)
					}
					if prefix.Contains(addr) {
						in = true
					}
				}
				i = j
			} else {
				in = netip.MustParseAddr(tok[i+1]) == addr
				i++
			}
			ok = ok && (in != neg)
		case "tcp", "udp":
			if tok[i+1] != "dport" {
				t.Fatalf("rule %q: %s without dport", rule, tok[i])
			}
			ok = ok && p.proto == tok[i] && portIn(tok[i+2], p.dport)
			i += 2
		case "icmpv6":
			ok = ok && p.proto == "icmpv6" && p.icmpType == tok[i+2]
			i += 2
		case "ct":
			if tok[i+1] == "state" {
				ok = ok && p.est
			} else {
				ok = ok && p.dnat
			}
			i += 2
		case "limit":
			action = "log"
			i = len(tok)
		case "accept", "drop", "return":
			action = tok[i]
		case "comment":
			return false, ""
		}
	}
	return ok, action
}

func tokenize(rule string) []string { return strings.Fields(rule) }

func globMatch(pattern, name string) bool {
	if prefix, ok := strings.CutSuffix(pattern, "*"); ok {
		return strings.HasPrefix(name, prefix)
	}
	return pattern == name
}

func portIn(spec string, port int) bool {
	lo, hi, found := strings.Cut(spec, "-")
	l, _ := strconv.Atoi(lo)
	h := l
	if found {
		h, _ = strconv.Atoi(hi)
	}
	return port >= l && port <= h
}

// evalIptables evaluates compiled iptables rules, in order, for the packet.
func evalIptables(t *testing.T, rules [][]string, p packet) verdict {
	t.Helper()
	var v verdict
	for _, rule := range rules {
		ok := true
		target := ""
		for i := 2; i < len(rule); i++ {
			neg := i > 0 && rule[i-1] == "!"
			switch rule[i] {
			case "-i", "-o":
				dev := p.iif
				if rule[i] == "-o" {
					dev = p.oif
				}
				pat := strings.TrimSuffix(rule[i+1], "+")
				m := dev == rule[i+1]
				if strings.HasSuffix(rule[i+1], "+") {
					m = strings.HasPrefix(dev, pat)
				}
				ok = ok && (m != neg)
				i++
			case "-d":
				ok = ok && p.dst == rule[i+1]
				i++
			case "-p":
				ok = ok && (p.proto == rule[i+1] || (rule[i+1] == "ipv6-icmp" && p.proto == "icmpv6"))
				i++
			case "--dport":
				spec := strings.ReplaceAll(rule[i+1], ":", "-")
				ok = ok && portIn(spec, p.dport)
				i++
			case "--icmpv6-type":
				ok = ok && p.icmpType == map[string]string{
					"neighbour-solicitation": "nd-neighbor-solicit", "neighbour-advertisement": "nd-neighbor-advert"}[rule[i+1]]
				i++
			case "--dst-range":
				lo, hi, _ := strings.Cut(rule[i+1], "-")
				addr := netip.MustParseAddr(p.dst)
				in := addr.Compare(netip.MustParseAddr(lo)) >= 0 && addr.Compare(netip.MustParseAddr(hi)) <= 0
				ok = ok && (in != neg)
				i++
			case "--ctstate":
				if rule[i+1] == "DNAT" {
					ok = ok && p.dnat
				} else {
					ok = ok && p.est
				}
				i++
			case "-j":
				target = rule[i+1]
				i++
			}
		}
		if !ok {
			continue
		}
		switch target {
		case "LOG":
			v.logged = true
		case "ACCEPT":
			v.result = "accept"
			return v
		case "DROP":
			v.result = "drop"
			return v
		case "RETURN":
			v.result = "pass"
			return v
		}
	}
	v.result = "pass"
	return v
}

func TestTheNftCompilerAllowsTheSamePathsAsTheIptablesCompiler(t *testing.T) {
	devices := map[string]string{"alpha": "vh0a0a0a0a0a0a", "beta": "vh0b0b0b0b0b0b", "gamma": "vh0c0c0c0c0c0c"}
	ports := map[string]int{"alpha": 41642, "beta": 41643}
	rules := []Rule{
		{From: "alpha", To: "beta", Ports: []string{"tcp/22", "udp/20-30"}},
		{From: "beta", To: "alpha"},
		{From: "alpha", To: Host, Ports: []string{"tcp/8080"}},
		{From: "beta", To: Host},
		{From: "gamma", To: Internet, Ports: []string{"tcp/443"}},
		{From: "alpha", To: Internet},
		{From: Host, To: "gamma"},
	}
	prefixes := []string{"2001:db8:1::/64"}
	guarded := []string{"eth0"}
	devs := []string{"eth0", "docker0", "vh0a0a0a0a0a0a", "vh0b0b0b0b0b0b", "vh0c0c0c0c0c0c"}
	dests4 := []string{"8.8.8.8", "10.1.2.3", "192.168.1.5", "127.0.0.1", "169.254.1.1", "172.20.0.1", "127.0.0.53"}
	dests6 := []string{"2606:4700::1", "fd00::1", "fe80::1", "::1", "2001:db8:1::5"}
	flows := []struct {
		proto string
		port  int
	}{{"tcp", 22}, {"udp", 25}, {"tcp", 443}, {"tcp", 8080}, {"udp", 5354}, {"tcp", 5354}, {"udp", 41642}, {"tcp", 9999}}
	ret := []string{"-A", ChainForward, "!", "-i", "vh+", "!", "-o", "vh+", "-j", "RETURN"}

	for _, mode := range []string{ModeEnforce, ModeObserve} {
		set := RuleSet{Mode: mode, Rules: rules}
		tail, _ := TailForMode(mode)
		v4, err := Compile(set, Topology{Devices: devices, DNSAddress: "127.0.0.53:5354", Ports: ports}, tail)
		if err != nil {
			t.Fatal(err)
		}
		v6, err := CompileIPv6(set, TopologyIPv6{Devices: devices, Ports: ports, HostPrefixes: prefixes, GuardedUpstreams: guarded}, tail)
		if err != nil {
			t.Fatal(err)
		}
		nft := mustNft(t, set, NftTopology{Devices: devices, DNSAddress: "127.0.0.53:5354", Ports: ports,
			IPv6: &NftIPv6{HostPrefixes: prefixes, GuardedUpstreams: guarded}})

		// The forward chain of iptables runs the guard, then the return of a packet that
		// touches no namespace device, then its own rules.
		forwardOf := func(c Compiled) [][]string {
			out := append([][]string{}, c.Guard...)
			out = append(out, ret)
			return append(out, c.Forward...)
		}

		compared := 0
		for _, in := range devs {
			for _, out := range devs {
				for _, fl := range flows {
					for _, flag := range []int{0, 1, 2} {
						est, dnat := flag == 1, flag == 2
						for _, d := range append(append([]string{}, dests4...), dests6...) {
							p := packet{iif: in, oif: out, proto: fl.proto, dport: fl.port, dst: d, est: est, dnat: dnat}
							ipt := v4
							if netip.MustParseAddr(d).Is6() {
								ipt = v6
							}
							if got, want := evalNft(t, nft.Forward, p), evalIptables(t, forwardOf(ipt), p); got != want {
								t.Errorf("%s forward %+v: nft %+v, iptables %+v", mode, p, got, want)
							}
							if got, want := evalNft(t, nft.Input, p), evalIptables(t, ipt.Out, p); got != want {
								t.Errorf("%s input %+v: nft %+v, iptables %+v", mode, p, got, want)
							}
							compared++
						}
					}
				}
			}
		}
		// Neighbour discovery enters the input chain only.
		for _, in := range devs {
			for _, kind := range []string{"nd-neighbor-solicit", "nd-neighbor-advert", "echo-request"} {
				p := packet{iif: in, proto: "icmpv6", dst: "fe80::1", icmpType: kind}
				if got, want := evalNft(t, nft.Input, p), evalIptables(t, v6.Out, p); got != want {
					t.Errorf("%s input %+v: nft %+v, iptables %+v", mode, p, got, want)
				}
			}
		}
		if compared < 1000 {
			t.Fatalf("compared only %d packets", compared)
		}
	}
}

func TestTheNftCompilerDeniesAPathThatNoRuleAllows(t *testing.T) {
	c := mustNft(t, RuleSet{}, nftTestTopology())
	p := packet{iif: "vh0a0a0a0a0a0a", oif: "vh0b0b0b0b0b0b", proto: "tcp", dport: 22, dst: "8.8.8.8"}
	if got := evalNft(t, c.Forward, p); got.result != "drop" {
		t.Errorf("alpha to beta with no rule = %+v, want drop", got)
	}
	p = packet{iif: "docker0", oif: "eth0", proto: "tcp", dport: 22, dst: "8.8.8.8"}
	if got := evalNft(t, c.Forward, p); got.result != "pass" {
		t.Errorf("a packet that touches no veth device = %+v, want pass", got)
	}
}

func TestCompileNftWritesTheNATRulesOfTheHostForBothFamilies(t *testing.T) {
	topo := nftTestTopology()
	topo.IPv6 = &NftIPv6{}
	c := mustNft(t, RuleSet{}, topo)

	wantPost := []string{
		"ip saddr 10.200.0.0/30 masquerade",
		"ip6 saddr fd5c:9a3e:7b10:1::/64 masquerade",
		"ip saddr 10.200.0.4/30 masquerade",
		"ip6 saddr fd5c:9a3e:7b10:2::/64 masquerade",
	}
	if !slices.Equal(c.Postrouting, wantPost) {
		t.Errorf("postrouting = %q, want %q", c.Postrouting, wantPost)
	}
	wantPre := []string{
		`iifname != "vh*" fib daddr type local udp dport 41642 dnat ip to 10.200.0.2:41642`,
		`iifname != "vh*" fib daddr type local udp dport 41642 dnat ip6 to [fd5c:9a3e:7b10:1::2]:41642`,
	}
	if !slices.Equal(c.Prerouting, wantPre) {
		t.Errorf("prerouting = %q, want %q", c.Prerouting, wantPre)
	}
}

func TestCompileNftWritesNoNATRuleForATailnetWithNoNATFacts(t *testing.T) {
	topo := nftTestTopology()
	topo.NAT = nil
	c := mustNft(t, RuleSet{}, topo)
	if len(c.Prerouting)+len(c.Postrouting) != 0 {
		t.Errorf("NAT rules = %q %q, want none", c.Prerouting, c.Postrouting)
	}
}

func TestCompileNftRejectsANATSourceThatIsNotACIDRNetwork(t *testing.T) {
	topo := nftTestTopology()
	topo.NAT["alpha"] = NftNAT{Source: "not-a-network"}
	if _, err := CompileNft(RuleSet{}, topo); err == nil {
		t.Error("CompileNft accepted an invalid NAT source")
	}
}

func TestCompileNftChangesTheFingerprintWhenANATRuleChanges(t *testing.T) {
	a := mustNft(t, RuleSet{}, nftTestTopology())
	topo := nftTestTopology()
	topo.NAT["alpha"] = NftNAT{Source: "10.200.0.10/30", Address: "10.200.0.10"}
	b := mustNft(t, RuleSet{}, topo)
	if a.Fingerprint() == b.Fingerprint() {
		t.Error("the fingerprint ignores the NAT rules")
	}
}
