package reconciler

import (
	"context"
	"fmt"
	"log"
	"strings"

	"hydrascale/internal/access"
	"hydrascale/internal/config"
	"hydrascale/internal/namespaces"
	"hydrascale/internal/nftables"
)

// Option changes one setting of a Reconciler at New.
type Option func(*Reconciler)

// WithFirewallBackend sets the firewall backend that the daemon reads from the key
// firewall_backend at start. The Reconciler never reads the key again, so a change of the
// key takes effect at a restart only.
func WithFirewallBackend(backend string) Option {
	return func(r *Reconciler) { r.firewallBackend = backend }
}

// FirewallBackend returns the firewall backend of this daemon: "iptables" or "nftables".
// It returns "iptables" when New received no WithFirewallBackend option.
func (r *Reconciler) FirewallBackend() string {
	if r.firewallBackend == "" {
		return config.BackendIptables
	}
	return r.firewallBackend
}

// InfraSubnet returns the subnet that holds every veth pair.
// A caller needs the subnet to report the address of a namespace, because the address
// comes from the subnet and the namespace name.
func (r *Reconciler) InfraSubnet() string {
	return r.infraSubnet
}

// ApplyAccess drives the host toward the rule set that the configuration file holds, and
// it records the event access.applied with the count of rules.
// count is the number of rules in the rule set that the caller wrote.
// ApplyAccess returns the error of the reconcile, and it records no event when the
// reconcile fails, because a failed reconcile applies nothing.
func (r *Reconciler) ApplyAccess(count int) error {
	if err := r.Reconcile(); err != nil {
		return err
	}
	r.emit("access.applied", "", fmt.Sprintf("%d rules", count))
	return nil
}

// AccessJumpPosition returns the position of the jump rule of the daemon in the parent
// chain, as the last tick measured it.
// parent is FORWARD or INPUT.
// AccessJumpPosition returns 0 before the first tick, and for a parent chain that held no
// jump rule on the last tick.
func (r *Reconciler) AccessJumpPosition(parent string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.jumpPositions[parent]
}

// reportJumps records the event access.jump_displaced for each jump rule of the daemon
// that another rule displaced, and for each parent chain that held no jump rule.
// placements holds one entry for each jump rule, as the chain writer measured it on this
// tick.
// reportJumps records one event for one change of position, therefore a host that keeps
// the same chain adds no event on the next tick.
func (r *Reconciler) reportJumps(placements []access.Placement) {
	for _, placement := range placements {
		r.mu.Lock()
		last, seen := r.jumpPositions[placement.Parent]
		r.jumpPositions[placement.Parent] = placement.Position
		r.mu.Unlock()

		if placement.Position == 1 || (seen && last == placement.Position) {
			continue
		}
		if placement.Position == 0 {
			r.emit("access.jump_displaced", "", fmt.Sprintf(
				"%s held no jump rule of the daemon, therefore the daemon wrote it at position 1",
				placement.Parent))
			continue
		}
		r.emit("access.jump_displaced", "", fmt.Sprintf(
			"the jump rule of %s is at position %d, below %s",
			placement.Parent, placement.Position, strings.Join(placement.Above, ", ")))
	}
}

// compileNft returns the compiled rules of the table inet hydrascale, with the IPv4 rules
// and the IPv6 rules of the tick. It reads the IPv6 facts of the host through planIPv6.
// compileNft returns an error when the host read or the compile fails.
func (r *Reconciler) compileNft(in accessInput) (access.Compiled, error) {
	plan, err := r.planIPv6(in)
	if err != nil {
		return access.Compiled{}, fmt.Errorf("IPv6: %w", err)
	}
	topo := access.NftTopology{Devices: in.devices, DNSAddress: in.dnsAddress, Ports: in.ports,
		NAT: make(map[string]access.NftNAT, len(in.devices))}
	for id := range in.devices {
		index := namespaces.VethIndex(namespaces.GetNamespaceName(id))
		_, source, _, address, err := namespaces.VethIPs(r.infraSubnet, index)
		if err != nil {
			return access.Compiled{}, fmt.Errorf("NAT rules of %s: %w", id, err)
		}
		_, nsIP6, _, prefix6 := namespaces.VethIPv6(index)
		topo.NAT[id] = access.NftNAT{Source: source, Address: address, Prefix6: prefix6,
			Address6: strings.TrimSuffix(nsIP6, "/64")}
	}
	if plan.mode != "" {
		topo.IPv6 = &access.NftIPv6{HostPrefixes: plan.topo.HostPrefixes, GuardedUpstreams: plan.topo.GuardedUpstreams}
	}
	nft, err := access.CompileNft(in.set, topo)
	if err != nil {
		return access.Compiled{}, fmt.Errorf("compile the local rule set: %w", err)
	}
	return access.Compiled{Nft: &nft}, nil
}

// applyNftAccess writes the table inet hydrascale. It records access.written when it
// wrote the table, and access.write_failed when a command failed. A failed write leaves
// the previous table, as applyAccess leaves the previous chains.
// applyNftAccess returns the compile input and true when the compile succeeded.
func (r *Reconciler) applyNftAccess(writer ChainWriter, in accessInput) (accessInput, bool) {
	compiled, err := r.compileNft(in)
	if err != nil {
		r.emit("access.write_failed", "", err.Error())
		return accessInput{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), accessTimeout)
	defer cancel()
	res, err := writer.Apply(ctx, compiled)
	if err != nil {
		r.emit("access.write_failed", "", err.Error())
		return in, true
	}
	if res.Wrote {
		r.emit("access.written", "", fmt.Sprintf("mode %s, %d forward rules, %d input rules",
			in.set.EffectiveMode(), len(compiled.Nft.Forward), len(compiled.Nft.Input)))
	}
	if in.set.EffectiveMode() == access.ModeEnforce {
		r.removeLegacyRules()
	}
	return in, true
}

// reportForeignDrops reads the whole ruleset of the host and records the event
// access.foreign_drop when the set of foreign drops changes. A foreign drop is a base
// chain of another program on the hook forward or input with the policy drop.
// reportForeignDrops reads nothing and records nothing on the backend iptables, and for a
// Reconciler that holds no runner. The first tick records an event only when it finds a
// foreign drop. A tick that finds the same set as the last tick records no event. A set
// that becomes empty records one event that says so.
// A failed read is logged once for each change of the error, and it leaves the last set in
// place, so a later successful read of the same set records no new event.
func (r *Reconciler) reportForeignDrops() {
	if r.FirewallBackend() != config.BackendNftables {
		return
	}
	r.mu.Lock()
	run := r.runner
	r.mu.Unlock()
	if run == nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), accessTimeout)
	defer cancel()
	_, rs, err := nftables.ListRuleset(ctx, run)
	if err != nil {
		r.mu.Lock()
		repeat := r.foreignReadError == err.Error()
		r.foreignReadError = err.Error()
		r.mu.Unlock()
		if !repeat {
			log.Printf("access: read the ruleset to find foreign drops: %v", err)
		}
		return
	}

	drops := access.FindForeignDrops(rs)
	description := access.DescribeForeignDrops(drops)
	// The hook of ts-input matters only while a namespace sends replies to the host.
	var hooks []access.TailscaleHook
	if r.hostAccessOn() {
		hooks = access.FindTailscaleInputHooks(rs)
		if len(hooks) > 0 {
			if description != "" {
				description += "; "
			}
			description += access.DescribeTailscaleHooks(hooks)
		}
	}

	r.mu.Lock()
	r.foreignReadError = ""
	changed := description != r.foreignDrops
	r.foreignDrops = description
	r.mu.Unlock()
	if !changed {
		return
	}
	if description == "" {
		r.emit("access.foreign_drop", "", "no foreign drop remains")
		return
	}
	var parts []string
	if len(drops) > 0 {
		parts = append(parts, fmt.Sprintf(
			"another program drops forwarded or input traffic that no rule accepts: %s; to remove the drop, %s",
			access.DescribeForeignDrops(drops), access.ForeignDropRemedies))
	}
	if len(hooks) > 0 {
		parts = append(parts, fmt.Sprintf(
			"the host tailscaled drops the replies that a namespace sends to the host: %s; to remove the drop, %s",
			access.DescribeTailscaleHooks(hooks), access.TailscaleHookRemedies))
	}
	r.emit("access.foreign_drop", "", strings.Join(parts, ". "))
}

// hostAccessOn reports whether at least one tailnet of the configuration file has host
// access. It returns false when the file does not load, because the tick records that error.
func (r *Reconciler) hostAccessOn() bool {
	cfg, err := config.LoadConfig(r.configPath)
	if err != nil {
		return false
	}
	for _, tn := range cfg.Tailnets {
		if cfg.TailnetHostAccess(tn.ID) {
			return true
		}
	}
	return false
}
