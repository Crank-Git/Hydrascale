package reconciler

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"hydrascale/internal/access"
	"hydrascale/internal/config"
	"hydrascale/internal/namespaces"
	"hydrascale/internal/nftables"
)

// switchTimeout bounds each group of commands of the backend switch. The switch runs once,
// before the first tick, so it is not subject to the limit of accessTimeout.
const switchTimeout = 30 * time.Second

// NamespaceRuleRemover removes the rules of one firewall backend that a namespace holds.
// namespaces.RealManager carries the ability. A test double does not have to.
type NamespaceRuleRemover interface {
	// RemoveNamespaceRules removes the rules of backend that the namespace holds on the
	// host and inside the namespace, and it returns the number of rules that it deleted.
	RemoveNamespaceRules(backend, nsName, infraSubnet string) (int, error)
}

// otherBackend returns the firewall backend that is not backend.
func otherBackend(backend string) string {
	if backend == config.BackendNftables {
		return config.BackendIptables
	}
	return config.BackendNftables
}

// realBackendWriters returns the chain writers that remove the host rules of backend.
// The IPv6 writer comes first, in the order that Shutdown uses.
func realBackendWriters(backend string) []ChainWriter {
	if backend == config.BackendNftables {
		return []ChainWriter{access.NewNftWriter()}
	}
	return []ChainWriter{access.NewWriterIPv6(), access.NewWriter()}
}

// SetBackendWriters replaces the function that returns the chain writers of the backend
// that the daemon does not run. A test replaces it.
func (r *Reconciler) SetBackendWriters(f func(backend string) []ChainWriter) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.otherWriters = f
}

// backendWriters returns the chain writers that hold the host rules of backend.
// For the backend of the daemon, they are the writers of the Reconciler. For the other
// backend, they come from otherWriters, and a Reconciler with no such function returns none.
func (r *Reconciler) backendWriters(backend string) []ChainWriter {
	r.mu.Lock()
	w4, w6, other := r.access, r.access6, r.otherWriters
	r.mu.Unlock()
	if backend == r.FirewallBackend() {
		var writers []ChainWriter
		if w6 != nil {
			writers = append(writers, w6)
		}
		if w4 != nil {
			writers = append(writers, w4)
		}
		return writers
	}
	if other == nil {
		return nil
	}
	return other(backend)
}

// liveBackends reports which backends hold rules of the daemon on the host now.
// The backend iptables holds them when the chain HYDRASCALE-FWD exists, and the backend
// nftables holds them when the table inet hydrascale exists (FR-nft-52). A program that the
// host does not hold counts as a backend with no rules.
// liveBackends returns an error when a read fails for another reason than an absent chain
// or an absent table.
func (r *Reconciler) liveBackends(ctx context.Context) (iptablesHeld, nftablesHeld bool, err error) {
	r.mu.Lock()
	run := r.runner
	r.mu.Unlock()
	if run == nil {
		return false, false, nil
	}
	var errs []error
	if _, lookErr := r.lookPath("iptables"); lookErr == nil {
		out, runErr := run.Run(ctx, "iptables", "-S", access.ChainForward)
		switch {
		case runErr == nil:
			iptablesHeld = true
		case strings.Contains(string(out), "No chain/target/match by that name"):
		default:
			errs = append(errs, fmt.Errorf("read the chain %s: %w: %s", access.ChainForward, runErr, strings.TrimSpace(string(out))))
		}
	}
	if _, lookErr := r.lookPath("nft"); lookErr == nil {
		_, _, listErr := nftables.ListTable(ctx, run, access.NftFamily, access.NftTable)
		switch {
		case listErr == nil:
			nftablesHeld = true
		case errors.Is(listErr, nftables.ErrNoTable):
		default:
			errs = append(errs, fmt.Errorf("read the table %s %s: %w", access.NftFamily, access.NftTable, listErr))
		}
	}
	return iptablesHeld, nftablesHeld, errors.Join(errs...)
}

// countHostRules returns the number of host rules that the removal of backend deletes from
// the filter chains and the table of the daemon. It counts the rules of the two chains and
// the two jump rules for iptables, and the rules of the table for nftables.
// countHostRules returns 0 for a read that fails, because the number is a report and the
// removal needs no number.
func (r *Reconciler) countHostRules(ctx context.Context, backend string) int {
	r.mu.Lock()
	run := r.runner
	r.mu.Unlock()
	if run == nil {
		return 0
	}
	if backend == config.BackendNftables {
		_, rs, err := nftables.ListTable(ctx, run, access.NftFamily, access.NftTable)
		if err != nil {
			return 0
		}
		return len(rs.Rules)
	}
	count := 0
	for _, tool := range []string{"iptables", "ip6tables"} {
		if _, err := r.lookPath(tool); err != nil {
			continue
		}
		out, err := run.Run(ctx, tool, "-S")
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(line, "-A "+access.ChainForward+" ") || strings.HasPrefix(line, "-A "+access.ChainOut+" ") ||
				strings.Contains(line, " -j "+access.ChainForward) || strings.Contains(line, " -j "+access.ChainOut) {
				count++
			}
		}
	}
	return count
}

// removeBackendRules removes the rules of backend from the host and from each namespace of
// nsNames, and it returns the number of rules that it deleted.
// A step that fails does not stop the remaining steps (FR-nft-56). removeBackendRules
// returns the failures together.
func (r *Reconciler) removeBackendRules(ctx context.Context, backend string, nsNames []string) (int, error) {
	var errs []error
	count := r.countHostRules(ctx, backend)
	for _, w := range r.backendWriters(backend) {
		if err := w.Teardown(ctx); err != nil {
			errs = append(errs, fmt.Errorf("remove the %s rules of the host: %w", backend, err))
		}
	}
	n, err := r.removeNamespaceRules(backend, nsNames)
	count += n
	if err != nil {
		errs = append(errs, err)
	}
	return count, errors.Join(errs...)
}

// removeNamespaceRules removes the rules of backend that each namespace of nsNames holds.
// It returns the number of rules that it deleted and the failures together. A Reconciler
// whose namespace manager has no ability to remove rules removes none.
func (r *Reconciler) removeNamespaceRules(backend string, nsNames []string) (int, error) {
	if r.remover == nil {
		return 0, nil
	}
	// A host that holds no program of the backend holds no rule of it.
	program := "iptables"
	if backend == config.BackendNftables {
		program = "nft"
	}
	if _, err := r.lookPath(program); err != nil {
		return 0, nil
	}
	var errs []error
	count := 0
	for _, nsName := range nsNames {
		n, err := r.remover.RemoveNamespaceRules(backend, nsName, r.infraSubnet)
		count += n
		if err != nil {
			errs = append(errs, fmt.Errorf("remove the %s rules of %s: %w", backend, nsName, err))
		}
	}
	return count, errors.Join(errs...)
}

// liveNamespaces returns the sorted names of the namespaces that the host holds.
func (r *Reconciler) liveNamespaces() ([]string, error) {
	actual, err := r.ActualState()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, state := range actual {
		if state.NsExists {
			names = append(names, state.NsName)
		}
	}
	sort.Strings(names)
	return names, nil
}

// SwitchBackend moves the rules of the daemon to the backend of the key firewall_backend
// when the host holds the rules of the other backend (FR-nft-52 and FR-nft-53).
//
// SwitchBackend writes the rules of the new backend first and removes the rules of the old
// backend after the write succeeds. A failed write leaves the old rules in place, and
// SwitchBackend returns an error that names the failure, so that the daemon stops with that
// message. A failed removal records teardown.failed and does not stop the daemon, because
// the new rules already hold the reachability (FR-nft-58). SwitchBackend records
// access.backend_switched with the old backend, the new backend, and the number of rules
// that the removal deleted.
// SwitchBackend changes nothing for a host that holds no rules of the other backend, and
// for a Reconciler that drives no live host.
func (r *Reconciler) SwitchBackend() error {
	ctx, cancel := context.WithTimeout(context.Background(), switchTimeout)
	defer cancel()

	iptablesHeld, nftablesHeld, err := r.liveBackends(ctx)
	readFailed := err != nil
	if readFailed {
		// A failed read states nothing about the rules, so the daemon keeps the rules that
		// it finds and the operator reads the cause. It deletes no rule and records no
		// backend, because it does not know which rules the host holds.
		r.emit("teardown.failed", "", "read the backend of the live rules: "+err.Error())
	}
	current := r.FirewallBackend()
	old := otherBackend(current)
	oldHeld := iptablesHeld
	if old == config.BackendNftables {
		oldHeld = nftablesHeld
	}
	if !oldHeld {
		// A host that ran the iptables backend keeps the NAT rules after a stop, and the
		// chains are gone. The switch removes those rules even then.
		// It runs once for each switch: the state file names the backend that wrote the
		// rules last, and a start that finds the file at the current backend runs nothing.
		if readFailed {
			return nil
		}
		if old == config.BackendIptables && r.leftoverRemovalDue() {
			if !r.removeLeftoverIptablesRules(old, current) {
				return nil
			}
		}
		r.recordBackend(current)
		return nil
	}

	if err := r.writeNewBackend(ctx); err != nil {
		r.emit("access.write_failed", "", fmt.Sprintf("switch from %s to %s: %v", old, current, err))
		// Only the old rules stay: the rules that the failed write left are removed.
		r.removeNewBackendRules(ctx, current)
		return fmt.Errorf("switch the firewall backend from %s to %s: the write of the %s rules failed, and the %s rules stay in place: %w",
			old, current, current, old, err)
	}

	names, err := r.liveNamespaces()
	var errs []error
	if err != nil {
		errs = append(errs, fmt.Errorf("read the namespaces: %w", err))
	}
	count, removeErr := r.removeBackendRules(ctx, old, names)
	if removeErr != nil {
		errs = append(errs, removeErr)
	}
	// The new rules hold the reachability, so a failed removal does not stop the daemon.
	// The next start reads the old rules again and retries the removal.
	_ = r.reportTeardown("", errs)
	r.recordBackend(current)
	if count > 0 {
		r.emit("access.backend_switched", "", fmt.Sprintf("from %s to %s, removed %d rules", old, current, count))
	}
	return nil
}

// removeLeftoverIptablesRules deletes the iptables NAT rules that the daemon wrote for each
// namespace when the host holds no chain of the iptables backend. It deletes each exact
// rule, and it counts a rule only when the delete removed one. It records
// access.backend_switched when the count is above 0. A host with no iptables program holds
// no such rule. It returns false when a step failed, so that the next start tries again.
func (r *Reconciler) removeLeftoverIptablesRules(old, current string) bool {
	names, err := r.liveNamespaces()
	var errs []error
	if err != nil {
		errs = append(errs, fmt.Errorf("read the namespaces: %w", err))
	}
	count, removeErr := r.removeNamespaceRules(old, names)
	if removeErr != nil {
		errs = append(errs, removeErr)
	}
	_ = r.reportTeardown("", errs)
	if count > 0 {
		r.emit("access.backend_switched", "", fmt.Sprintf("from %s to %s, removed %d rules", old, current, count))
	}
	return len(errs) == 0
}

// SetBackendStatePath sets the file that records the backend that wrote the rules last.
// A Reconciler with no path records nothing, and it treats the file as absent.
func (r *Reconciler) SetBackendStatePath(path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.backendStatePath = path
}

// leftoverRemovalDue reports whether the removal of the leftover iptables rules runs now.
// It runs when the state file names iptables and when the file is absent or unreadable,
// which is the case for an upgrade from a version that wrote no file. A file that names
// nftables means that the removal already ran for this switch.
func (r *Reconciler) leftoverRemovalDue() bool {
	r.mu.Lock()
	path := r.backendStatePath
	r.mu.Unlock()
	if path == "" {
		return true
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return true
	}
	return strings.TrimSpace(string(data)) != config.BackendNftables
}

// recordBackend writes the name of backend into the state file. The mode of the file is 0600. A failed write records access.write_failed and the
// daemon continues, because the next start then runs the removal once more.
func (r *Reconciler) recordBackend(backend string) {
	r.mu.Lock()
	path := r.backendStatePath
	r.mu.Unlock()
	if path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		r.emit("access.write_failed", "", "record the firewall backend: "+err.Error())
		return
	}
	if err := os.WriteFile(path, []byte(backend+"\n"), 0o600); err != nil {
		r.emit("access.write_failed", "", "record the firewall backend: "+err.Error())
	}
}

// removeNewBackendRules deletes the rules that a failed write of backend left on the host:
// the host rules and the rules of each namespace. A step that fails does not stop the
// remaining steps, and removeNewBackendRules records teardown.failed for the failures.
func (r *Reconciler) removeNewBackendRules(ctx context.Context, backend string) {
	var errs []error
	for _, w := range r.backendWriters(backend) {
		if err := w.Teardown(ctx); err != nil {
			errs = append(errs, fmt.Errorf("remove the %s rules of the host: %w", backend, err))
		}
	}
	names, err := r.liveNamespaces()
	if err != nil {
		errs = append(errs, fmt.Errorf("read the namespaces: %w", err))
	}
	if _, err := r.removeNamespaceRules(backend, names); err != nil {
		errs = append(errs, err)
	}
	_ = r.reportTeardown("", errs)
}

// writeNewBackend writes the host rules of the backend of the daemon, the host nat rules of
// the namespaces that the host holds, and the nat rules inside those namespaces.
// writeNewBackend returns every failure together, and it returns an error for the first
// failed chain write, so that the old rules stay.
func (r *Reconciler) writeNewBackend(ctx context.Context) error {
	r.mu.Lock()
	writer, writer6 := r.access, r.access6
	r.mu.Unlock()
	if writer == nil {
		return errors.New("the daemon holds no chain writer")
	}
	in, err := r.compileAccess()
	if err != nil {
		return err
	}
	nft := r.FirewallBackend() == config.BackendNftables
	var errs []error
	if nft {
		compiled, err := r.compileNft(in)
		if err != nil {
			return err
		}
		if _, err := writer.Apply(ctx, compiled); err != nil {
			return err
		}
	} else {
		if _, err := writer.Apply(ctx, in.compiled); err != nil {
			return err
		}
		if writer6 != nil {
			plan, err := r.planIPv6(in)
			if err != nil {
				return fmt.Errorf("IPv6: %w", err)
			}
			if plan.mode != "" {
				if _, err := writer6.Apply(ctx, plan.compiled); err != nil {
					return fmt.Errorf("IPv6: %w", err)
				}
			}
		}
	}

	actual, err := r.ActualState()
	if err != nil {
		return err
	}
	cfg, cfgErr := config.LoadConfig(r.configPath)
	if cfgErr != nil {
		return cfgErr
	}
	ids := make([]string, 0, len(actual))
	for id := range actual {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		state := actual[id]
		if !state.NsExists {
			continue
		}
		index := namespaces.VethIndex(state.NsName)
		if !nft && r.path != nil {
			if _, err := r.path.EnsureForwardPath(state.NsName, index, r.infraSubnet); err != nil {
				errs = append(errs, fmt.Errorf("write the nat rules of %s: %w", state.NsName, err))
			}
		}
		if r.ha != nil && cfg.TailnetHostAccess(id) {
			if err := r.writeHostAccess(id, state.NsName, index, publishOf(cfg, id)); err != nil {
				errs = append(errs, fmt.Errorf("write the host access rules of %s: %w", state.NsName, err))
			}
		}
	}
	return errors.Join(errs...)
}

// CheckBackendReload records access.backend_reload_ignored when the key firewall_backend in
// the configuration file differs from the backend that the daemon runs. The daemon reads the
// key once, at start, so a reload keeps the running backend and a restart applies the change.
// CheckBackendReload records nothing when the file does not load, because the reload reports
// that failure.
func (r *Reconciler) CheckBackendReload() {
	cfg, err := config.LoadConfig(r.configPath)
	if err != nil {
		return
	}
	if want := cfg.EffectiveFirewallBackend(); want != r.FirewallBackend() {
		r.emit("access.backend_reload_ignored", "",
			fmt.Sprintf("firewall_backend is %s in the file and the daemon runs %s; a restart applies the change", want, r.FirewallBackend()))
	}
}
