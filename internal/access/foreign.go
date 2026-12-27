package access

import (
	"fmt"
	"sort"
	"strings"

	"hydrascale/internal/nftables"
)

// ForeignDrop is a base chain of another program that drops the traffic that no rule
// accepts: it sits on the hook forward or input, and its policy is drop.
type ForeignDrop struct {
	Family   string
	Table    string
	Chain    string
	Hook     string
	Priority int
	Policy   string
}

// FindForeignDrops returns each base chain of rs on the hook forward or input with the
// policy drop, in a table other than the table of the daemon. The result is sorted, so
// two reads of one ruleset give two equal results.
// A drop rule under the policy accept is not a foreign drop. A table of iptables-nft
// counts, because nft lists it.
func FindForeignDrops(rs nftables.Ruleset) []ForeignDrop {
	var drops []ForeignDrop
	for _, c := range rs.Chains {
		if c.Family == "inet" && c.Table == "hydrascale" {
			continue
		}
		if c.Policy != "drop" || (c.Hook != "forward" && c.Hook != "input") {
			continue
		}
		drops = append(drops, ForeignDrop{
			Family: c.Family, Table: c.Table, Chain: c.Name,
			Hook: c.Hook, Priority: c.Priority, Policy: c.Policy,
		})
	}
	sort.Slice(drops, func(i, j int) bool { return drops[i].String() < drops[j].String() })
	return drops
}

// String names the family, the table, the chain, the hook, the priority, and the policy.
func (d ForeignDrop) String() string {
	return fmt.Sprintf("%s %s %s (hook %s, priority %d, policy %s)",
		d.Family, d.Table, d.Chain, d.Hook, d.Priority, d.Policy)
}

// DescribeForeignDrops joins the description of each foreign drop into one sentence part
// for an event message.
func DescribeForeignDrops(drops []ForeignDrop) string {
	parts := make([]string, len(drops))
	for i, d := range drops {
		parts[i] = d.String()
	}
	return strings.Join(parts, "; ")
}

// ForeignDropRemedies names the two ways to remove a foreign drop. The refusal at start and
// the event access.foreign_drop both carry it, so the operator reads the same advice in
// both places.
const ForeignDropRemedies = "set the Docker key firewall-backend to nftables (or change the policy of the other program), " +
	"or set firewall_backend: iptables in Hydrascale"

// ForwardDrops returns the foreign drops on the hook forward. Such a chain drops tailnet
// traffic, and an accept in the table of the daemon cannot stop it. A drop on the hook
// input does not stop forwarded traffic, so the result omits it.
func ForwardDrops(drops []ForeignDrop) []ForeignDrop {
	var out []ForeignDrop
	for _, d := range drops {
		if d.Hook == "forward" {
			out = append(out, d)
		}
	}
	return out
}

// RefuseForwardDrops returns the error that stops the start of the daemon when rs holds a
// foreign drop on the hook forward, and nil otherwise. The message names the family, the
// table, and the chain of each drop, and it names the remedies.
func RefuseForwardDrops(rs nftables.Ruleset) error {
	drops := ForwardDrops(FindForeignDrops(rs))
	if len(drops) == 0 {
		return nil
	}
	return fmt.Errorf("firewall_backend nftables: another program drops forwarded traffic that no rule accepts, "+
		"and an accept in the table inet hydrascale cannot stop it: %s; to start the daemon, %s",
		DescribeForeignDrops(drops), ForeignDropRemedies)
}

// TailscaleInputChain is the chain that the host tailscaled writes in the netfilter mode
// on. Its rule `ip saddr 100.64.0.0/10 iifname != "tailscale0" drop` drops a reply that a
// namespace sends to the host, and an accept in another table cannot stop it.
const TailscaleInputChain = "ts-input"

// TailscaleHookRemedies names the three ways to stop the drop of ts-input. The control server
// sends the node attribute, and tailscaled v1.98 and later then writes a return in place of
// the drop.
const TailscaleHookRemedies = "run tailscale set --netfilter-mode=nodivert on the host tailscaled, " +
	"or give the host the node attribute disable-linux-cgnat-drop-rule in the policy of its tailnet, " +
	"or set firewall_backend: iptables in Hydrascale"

// TailscaleHook is a base chain on the hook input that jumps to a chain ts-input that drops
// traffic.
type TailscaleHook struct {
	Family string
	Table  string
	Chain  string
}

// String names the family, the table, and the chain of the hook.
func (h TailscaleHook) String() string {
	return fmt.Sprintf("%s %s %s jumps to %s", h.Family, h.Table, h.Chain, TailscaleInputChain)
}

// FindTailscaleInputHooks returns each base chain of rs on the hook input, in a table other
// than the table of the daemon, with a rule that jumps or goes to a chain ts-input that
// holds a drop rule. The result is empty in two cases. A host tailscaled in the netfilter
// mode nodivert writes the chain and no such jump. A host tailscaled with the node attribute
// disable-linux-cgnat-drop-rule writes the jump and no drop rule. The result is sorted.
func FindTailscaleInputHooks(rs nftables.Ruleset) []TailscaleHook {
	input := map[[3]string]bool{}
	for _, c := range rs.Chains {
		if c.Hook == "input" && !(c.Family == NftFamily && c.Table == NftTable) {
			input[[3]string{c.Family, c.Table, c.Name}] = true
		}
	}
	drops := map[[2]string]bool{}
	for _, r := range rs.Rules {
		if r.Chain == TailscaleInputChain && r.Drops() {
			drops[[2]string{r.Family, r.Table}] = true
		}
	}
	seen := map[TailscaleHook]bool{}
	var hooks []TailscaleHook
	for _, r := range rs.Rules {
		if !input[[3]string{r.Family, r.Table, r.Chain}] || !drops[[2]string{r.Family, r.Table}] {
			continue
		}
		for _, target := range r.JumpTargets() {
			h := TailscaleHook{Family: r.Family, Table: r.Table, Chain: r.Chain}
			if target == TailscaleInputChain && !seen[h] {
				seen[h] = true
				hooks = append(hooks, h)
			}
		}
	}
	sort.Slice(hooks, func(i, j int) bool { return hooks[i].String() < hooks[j].String() })
	return hooks
}

// DescribeTailscaleHooks joins the description of each hook into one sentence part.
func DescribeTailscaleHooks(hooks []TailscaleHook) string {
	parts := make([]string, len(hooks))
	for i, h := range hooks {
		parts[i] = h.String()
	}
	return strings.Join(parts, "; ")
}

// RefuseTailscaleInputHook returns the error that stops the start of the daemon when a
// namespace has host access and rs holds a hook of ts-input, and nil otherwise.
// hostAccess is true when at least one tailnet has host access, because a namespace with
// no host access sends no reply to the host.
func RefuseTailscaleInputHook(rs nftables.Ruleset, hostAccess bool) error {
	if !hostAccess {
		return nil
	}
	hooks := FindTailscaleInputHooks(rs)
	if len(hooks) == 0 {
		return nil
	}
	return fmt.Errorf("firewall_backend nftables: the host tailscaled drops the replies that a namespace sends to the host, "+
		"and an accept in the table inet hydrascale cannot stop it: %s; to start the daemon, %s",
		DescribeTailscaleHooks(hooks), TailscaleHookRemedies)
}
