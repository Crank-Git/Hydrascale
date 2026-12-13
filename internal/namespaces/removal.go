package namespaces

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"hydrascale/internal/access"
	"hydrascale/internal/config"
	"hydrascale/internal/nftables"
)

// RemovalPlan states what the daemon does on this host when it removes one tailnet.
//
// The console dialog of FR-console-29 names every command before the operator confirms,
// therefore the daemon states them and the console repeats no rule of its own.
//
// Namespace holds the network namespace name. HostVeth holds the host side device of the
// veth pair. StateDir holds the directory that carries the node private key. RuleCount
// holds the number of rules that the removal deletes, and Commands holds every step in the
// order that the removal runs it. With the backend iptables, the rules are the iptables
// and ip6tables rules. With the backend nftables, the rules are the objects of the
// namespace table, which the removal deletes with the namespace.
//
// The daemon runs the `iptables`, `ip6tables`, and `ip` steps as commands. It removes the
// files itself with the Go standard library, and the plan states those two steps in shell
// form, because the operator reads what changes on the host.
type RemovalPlan struct {
	Namespace string
	HostVeth  string
	StateDir  string
	RuleCount int
	Commands  []string
}

// vethTeardownRules returns the iptables rules that TeardownVeth deletes for nsName.
// vethTeardownRules returns an error when infraSubnet holds no veth addresses.
func vethTeardownRules(nsName string, infraSubnet string) ([][]string, error) {
	hostVeth, _ := VethNames(nsName)
	index := VethIndex(nsName)
	_, nsIP, _, nsAddr, err := VethIPs(infraSubnet, index)
	if err != nil {
		return nil, fmt.Errorf("veth IPs for %s: %w", nsName, err)
	}
	// The two FORWARD deletes stay, because a host that ran version 0.9 still holds the
	// rules that this version does not write. RemoveLegacyForwardRules removes them for a
	// namespace that keeps running.
	return [][]string{
		{"-D", "FORWARD", "-i", hostVeth, "-j", "ACCEPT"},
		{"-D", "FORWARD", "-o", hostVeth, "-m", "state", "--state", "RELATED,ESTABLISHED", "-j", "ACCEPT"},
		{"-t", "nat", "-D", "POSTROUTING", "-s", nsIP, "-j", "MASQUERADE"},
		append([]string{"-t", "nat", "-D"}, listenForward(nsAddr, ListenPort(index))...),
	}, nil
}

// PlanRemoval returns the plan for the tailnet with the identifier id.
//
// stateBase is the directory that holds one state directory per tailnet, which is
// daemon.DefaultStateDir on the host. infraSubnet is the subnet that carries the veth
// addresses.
//
// PlanRemoval returns an error when id is not an identifier that the configuration loader
// accepts, and when the identifier leaves stateBase. PlanRemoval runs no command.
//
// backend is the firewall backend of the daemon. With the backend nftables, the plan lists
// the `nft` commands in place of the iptables commands (FR-nft-59).
func PlanRemoval(id string, infraSubnet string, stateBase string, backend string) (RemovalPlan, error) {
	stateDir, ok := config.SafeStateDir(stateBase, id)
	if !ok {
		return RemovalPlan{}, fmt.Errorf("id %q is not a tailnet identifier that the daemon accepts", id)
	}

	nsName := GetNamespaceName(id)
	hostVeth, _ := VethNames(nsName)

	if backend == config.BackendNftables {
		return RemovalPlan{
			Namespace: nsName,
			HostVeth:  hostVeth,
			StateDir:  stateDir,
			// The namespace table is the one object that the removal deletes. The table of
			// the host holds the rules of the veth pair, and the next tick writes it again
			// without them.
			RuleCount: 1,
			Commands: []string{
				"ip netns exec " + nsName + " nft delete table " + access.NftFamily + " " + access.NftTable,
				"ip link del " + hostVeth,
				"ip netns del " + nsName,
				"rm -f " + filepath.Join("/etc/netns", nsName, "resolv.conf"),
				"rm -rf " + stateDir,
			},
		}, nil
	}

	rules, err := vethTeardownRules(nsName, infraSubnet)
	if err != nil {
		return RemovalPlan{}, err
	}

	rules6 := vethTeardownRulesIPv6(nsName)
	commands := make([]string, 0, len(rules)+len(rules6)+4)
	for _, rule := range rules {
		commands = append(commands, "iptables "+strings.Join(rule, " "))
	}
	for _, rule := range rules6 {
		commands = append(commands, "ip6tables "+strings.Join(rule, " "))
	}
	commands = append(commands,
		"ip link del "+hostVeth,
		"ip netns del "+nsName,
		"rm -f "+filepath.Join("/etc/netns", nsName, "resolv.conf"),
		"rm -rf "+stateDir,
	)

	return RemovalPlan{
		Namespace: nsName,
		HostVeth:  hostVeth,
		StateDir:  stateDir,
		RuleCount: len(rules) + len(rules6),
		Commands:  commands,
	}, nil
}

// teardownVethRules deletes every rule that vethTeardownRules names and returns the failed
// deletes together.
func (m *RealManager) teardownVethRules(nsName string, infraSubnet string) []error {
	// With the backend nftables, the host table holds no rule for a namespace that the
	// configuration no longer declares, because the next write replaces the whole table.
	if m.nftables() {
		return nil
	}
	var errs []error
	if m.hasProgram("iptables") {
		rules, err := vethTeardownRules(nsName, infraSubnet)
		if err != nil {
			return []error{err}
		}
		for _, rule := range rules {
			errs = append(errs, m.deleteRule("iptables", rule...))
		}
	}
	if m.hasProgram("ip6tables") {
		for _, rule := range vethTeardownRulesIPv6(nsName) {
			errs = append(errs, m.deleteRule("ip6tables", rule...))
		}
	}
	return errs
}

// RemoveNamespaceRules removes the rules of backend that the namespace nsName holds, on the
// host and inside the namespace, and it returns the number of rules that it deleted.
// backend is "iptables" or "nftables".
//
// With the backend iptables, it deletes the nat rules of the host for the veth pair and the
// nat rules inside the namespace, with each published port rule. With the backend nftables,
// it deletes the table inet hydrascale inside the namespace. The table of the host is a
// table of the whole host, therefore the chain writer removes it and this method does not.
// A step that fails does not stop the remaining steps. RemoveNamespaceRules returns the
// failures together, and it treats a rule that is already absent as success.
func (m *RealManager) RemoveNamespaceRules(backend, nsName, infraSubnet string) (int, error) {
	switch backend {
	case config.BackendNftables:
		return m.removeNftNamespaceTable(nsName)
	case config.BackendIptables:
		return m.removeIptablesRules(nsName, infraSubnet)
	}
	return 0, fmt.Errorf("remove the rules of %s: %q is not a firewall backend", nsName, backend)
}

// removeNftNamespaceTable deletes the table inet hydrascale inside the namespace and
// returns the number of rules that the table held.
func (m *RealManager) removeNftNamespaceTable(nsName string) (int, error) {
	run := nsRunner{inner: m.runner(), ns: nsName}
	ctx := context.Background()
	_, rs, err := nftables.ListTable(ctx, run, access.NftFamily, access.NftTable)
	if errors.Is(err, nftables.ErrNoTable) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read the nftables table of %s: %w", nsName, err)
	}
	if err := nftables.DeleteTable(ctx, run, access.NftFamily, access.NftTable); err != nil {
		return 0, fmt.Errorf("delete the nftables table of %s: %w", nsName, err)
	}
	return len(rs.Rules), nil
}

// removeIptablesRules deletes the iptables rules that the namespace nsName holds on the
// host and inside the namespace.
func (m *RealManager) removeIptablesRules(nsName, infraSubnet string) (int, error) {
	hostRules, err := vethTeardownRules(nsName, infraSubnet)
	if err != nil {
		return 0, err
	}
	var errs []error
	count := 0
	del := func(name string, args ...string) {
		// -w makes the command wait for the xtables lock, so that a lock that another
		// program holds does not fail the delete.
		removed, err := m.deleteRuleCounted(name, append([]string{"-w"}, args...)...)
		if removed {
			count++
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	for _, rule := range hostRules {
		del("iptables", rule...)
	}
	for _, rule := range vethTeardownRulesIPv6(nsName) {
		del("ip6tables", rule...)
	}

	_, nsVeth := VethNames(nsName)
	_, nsIPRange, _, _, err := VethIPs(infraSubnet, VethIndex(nsName))
	if err != nil {
		return count, errors.Join(append(errs, err)...)
	}
	n, nsErrs := m.removeNamespaceNAT(nsName, nsVeth, nsIPRange, true)
	return count + n, errors.Join(append(errs, nsErrs...)...)
}
