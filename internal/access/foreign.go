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
