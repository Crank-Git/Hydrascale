package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"hydrascale/internal/execx"
	"hydrascale/internal/namespaces"
	"hydrascale/internal/nftables"
)

// DefaultStateDir is the base directory for per-tailnet state.
const DefaultStateDir = "/var/lib/hydrascale/state"

// TailscaleStatus represents parsed tailscale status --json output.
//
// BackendState holds the state word that tailscaled reports, which is "Running" for a node
// that is logged in and "NeedsLogin" for a node that is not. AuthURL holds the address
// that authorizes the node, and tailscaled fills it for "NeedsLogin" only. The console
// shows both, therefore the daemon reads both rather than inventing a state word.
type TailscaleStatus struct {
	Self           StatusNode            `json:"Self"`
	Peer           map[string]StatusNode `json:"Peer"`
	MagicDNSSuffix string                `json:"MagicDNSSuffix"`
	BackendState   string                `json:"BackendState"`
	AuthURL        string                `json:"AuthURL"`

	// SplitDNSRoutes holds the split DNS domains of the tailnet. The field is not part of
	// `tailscale status --json`; the reconciler fills it from GetSplitDNSRoutes, so that
	// ParsePeers reads the domains with the rest of the status. See FR-split-2.
	SplitDNSRoutes []string `json:"-"`
}

// StatusNode represents a node in tailscale status.
type StatusNode struct {
	HostName     string    `json:"HostName"`
	DNSName      string    `json:"DNSName"`
	OS           string    `json:"OS"`
	TailscaleIPs []string  `json:"TailscaleIPs"`
	AllowedIPs   []string  `json:"AllowedIPs"`
	Online       bool      `json:"Online"`
	LastSeen     time.Time `json:"LastSeen"`
	// CapMap holds the capability records of the node. A Tailscale service reaches the
	// daemon here rather than through the peer list. The records of one map hold several
	// shapes, so the daemon keeps them as raw JSON and reads only the keys that name a
	// service. See StatusNode.Services.
	CapMap map[string][]json.RawMessage `json:"CapMap,omitempty"`
}

// ServiceCapKeyPrefix is the prefix of the capability key that names a service. The control
// server writes it as `services/<name>`.
const ServiceCapKeyPrefix = "services/"

// ServiceNamePrefix is the prefix that the control server puts on the name inside a service
// record.
const ServiceNamePrefix = "svc:"

// ServiceEndpoint is one record of a Tailscale service, as the control server reports it in
// the capability map of the node that collects the endpoints of that service.
//
// Name carries the prefix `svc:`, which is not a DNS label. Addrs holds every address that
// the service answers on. Ports holds entries of the form `tcp:443`.
type ServiceEndpoint struct {
	Name  string   `json:"Name"`
	Addrs []string `json:"Addrs"`
	Ports []string `json:"Ports"`
}

// Services returns every Tailscale service that this node reports.
//
// A service is not a peer, and the status holds no peer entry for it. The control server
// reports it as a capability, under a key of the form `services/<name>`, on the node that
// collects its endpoints. Services keeps a record when the key names a service or the record
// names itself with the prefix `svc:`. It drops a record that holds no name or no address,
// because no route and no host name reaches either one.
//
// One key that holds a record of another shape is skipped rather than failing the status.
// Services sorts by name, because map iteration has no order.
func (n StatusNode) Services() []ServiceEndpoint {
	if len(n.CapMap) == 0 {
		return nil
	}
	var out []ServiceEndpoint
	for key, records := range n.CapMap {
		keyNamesService := strings.HasPrefix(key, ServiceCapKeyPrefix)
		for _, raw := range records {
			var endpoint ServiceEndpoint
			if err := json.Unmarshal(raw, &endpoint); err != nil {
				continue
			}
			if !keyNamesService && !strings.HasPrefix(endpoint.Name, ServiceNamePrefix) {
				continue
			}
			if endpoint.Name == "" || len(endpoint.Addrs) == 0 {
				continue
			}
			out = append(out, endpoint)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// CollectServices returns every Tailscale service that a status reports.
//
// The control server attaches a service to the node that collects its endpoints, and the
// daemon does not know which node that is, so CollectServices reads the capability map of
// every node in the status. A service that two nodes report arrives once, with the addresses
// and the ports of both reports merged.
func CollectServices(status *TailscaleStatus) []ServiceEndpoint {
	if status == nil {
		return nil
	}
	nodes := make([]StatusNode, 0, len(status.Peer)+1)
	nodes = append(nodes, status.Self)
	for _, node := range status.Peer {
		nodes = append(nodes, node)
	}

	var out []ServiceEndpoint
	byName := make(map[string]int)
	for _, node := range nodes {
		for _, endpoint := range node.Services() {
			if index, seen := byName[endpoint.Name]; seen {
				out[index].Addrs = mergeUnique(out[index].Addrs, endpoint.Addrs)
				out[index].Ports = mergeUnique(out[index].Ports, endpoint.Ports)
				continue
			}
			byName[endpoint.Name] = len(out)
			out = append(out, endpoint)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// mergeUnique returns list with every value of extra that list does not hold appended.
func mergeUnique(list, extra []string) []string {
	hold := make(map[string]bool, len(list))
	for _, value := range list {
		hold[value] = true
	}
	for _, value := range extra {
		if !hold[value] {
			list = append(list, value)
			hold[value] = true
		}
	}
	return list
}

// UnprotectedRecord is what the __nsdaemon helper writes when the overlay mount on /etc
// fails. Reason holds the mount error text. Allowed is true when
// dns.allow_unprotected let the child start without the overlay mount.
type UnprotectedRecord struct {
	Reason  string `json:"reason"`
	Allowed bool   `json:"allowed"`
}

// UnprotectedFilePath returns the file in which the __nsdaemon helper of a tailnet
// records an overlay mount failure.
func UnprotectedFilePath(tailnetID string) string {
	return filepath.Join(DefaultStateDir, tailnetID, "dns-unprotected")
}

// ReadUnprotected returns the record at path. The second result is false when the file
// is absent, which means that the overlay mount holds.
func ReadUnprotected(path string) (UnprotectedRecord, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return UnprotectedRecord{}, false
	}
	var rec UnprotectedRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return UnprotectedRecord{Reason: fmt.Sprintf("unreadable DNS protection record: %v", err)}, true
	}
	return rec, true
}

// Manager defines the interface for daemon lifecycle operations.
type Manager interface {
	Start(tailnetID, nsName string, allowUnprotected bool) error
	UnprotectedDNS(tailnetID string) (UnprotectedRecord, bool)
	Stop(nsName, tailnetID string) error
	CheckHealth(nsName, tailnetID string) (string, error)
	GetSocketPath(tailnetID string) string
	AuthorizeDaemon(tailnetID, nsName, authKey, controlURL string) error
	RefreshDNSConfigIfReady(tailnetID, nsName string) (bool, error)
	GetStatus(ctx context.Context, nsName, tailnetID string) (*TailscaleStatus, error)
	GetSplitDNSRoutes(ctx context.Context, nsName, tailnetID string) ([]string, error)
}

// RealManager implements Manager using real system calls.
//
// Runner runs every command that completes. Starter starts tailscaled, which outlives the
// call. A test replaces both with an execx.Recorder and asserts the exact argument list.
// StateDir names the base directory of the per-tailnet state, so a test writes into a
// temporary directory.
type RealManager struct {
	Runner   execx.Runner
	Starter  execx.Starter
	StateDir string
	// FirewallBackend holds the value of the key firewall_backend: "iptables" or
	// "nftables". An empty value means "iptables". With "nftables", Start sets
	// TS_DEBUG_FIREWALL_MODE=nftables for tailscaled, and CheckHealth reads the tables.
	FirewallBackend string
	// OnEvent receives the events that the manager records. It can be nil.
	OnEvent func(eventType, tailnetID, message string)

	modeMu      sync.Mutex
	modeChecked map[string]bool
	modeMissing map[string]int
}

// NewRealManager returns a new RealManager that runs a command on the host.
func NewRealManager() *RealManager {
	return &RealManager{
		Runner:   execx.OSRunner{},
		Starter:  execx.OSStarter{},
		StateDir: DefaultStateDir,
	}
}

// runner returns the command runner. A RealManager with no Runner runs on the host.
func (m *RealManager) runner() execx.Runner {
	if m.Runner == nil {
		return execx.OSRunner{}
	}
	return m.Runner
}

// starter returns the child starter. A RealManager with no Starter starts on the host.
func (m *RealManager) starter() execx.Starter {
	if m.Starter == nil {
		return execx.OSStarter{}
	}
	return m.Starter
}

// stateDir returns the base directory of the per-tailnet state.
func (m *RealManager) stateDir() string {
	if m.StateDir == "" {
		return DefaultStateDir
	}
	return m.StateDir
}

// socketPath returns the tailscaled socket path of a tailnet.
func (m *RealManager) socketPath(tailnetID string) string {
	return filepath.Join(m.stateDir(), tailnetID, "tailscaled.sock")
}

// unprotectedFilePath returns the file in which the __nsdaemon helper of a tailnet
// records an overlay mount failure.
func (m *RealManager) unprotectedFilePath(tailnetID string) string {
	return filepath.Join(m.stateDir(), tailnetID, "dns-unprotected")
}

func (m *RealManager) UnprotectedDNS(tailnetID string) (UnprotectedRecord, bool) {
	return ReadUnprotected(m.unprotectedFilePath(tailnetID))
}

func (m *RealManager) GetSocketPath(tailnetID string) string {
	return m.socketPath(tailnetID)
}

// GetStatus returns parsed tailscale status for a tailnet.
// The provided context is used as the parent; a 5-second hard timeout is applied on top.
func GetStatus(ctx context.Context, namespaceName string, tailnetID string) (*TailscaleStatus, error) {
	return NewRealManager().GetStatus(ctx, namespaceName, tailnetID)
}

// GetStatus returns parsed tailscale status for a tailnet.
// The provided context is used as the parent; a 5-second hard timeout is applied on top.
func (m *RealManager) GetStatus(ctx context.Context, namespaceName string, tailnetID string) (*TailscaleStatus, error) {
	socketPath := m.socketPath(tailnetID)

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	output, err := m.runner().Run(ctx, "ip", "netns", "exec", namespaceName,
		"tailscale", "--socket="+socketPath, "status", "--json")
	if err != nil {
		return nil, fmt.Errorf("failed to get tailscale status for %s: %w", tailnetID, err)
	}

	var status TailscaleStatus
	if err := json.Unmarshal(output, &status); err != nil {
		return nil, fmt.Errorf("failed to parse status JSON for %s: %w", tailnetID, err)
	}

	return &status, nil
}

// GetSplitDNSRoutes returns the sorted split DNS domains of a tailnet.
// It runs `tailscale dns status --json` inside the namespace, because the command needs the
// socket of that tailscaled. The command reports a map of domain to resolver list; the
// daemon needs the domains alone, because each domain reaches the veth device of its tailnet
// and the DNAT rule inside the namespace sends the query to 100.100.100.100. See FR-split-1.
// A missing or empty SplitDNSRoutes field returns an empty slice and no error.
func (m *RealManager) GetSplitDNSRoutes(ctx context.Context, namespaceName string, tailnetID string) ([]string, error) {
	socketPath := m.socketPath(tailnetID)

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	output, err := m.runner().Run(ctx, "ip", "netns", "exec", namespaceName,
		"tailscale", "--socket="+socketPath, "dns", "status", "--json")
	if err != nil {
		return nil, fmt.Errorf("failed to get split DNS of %s: %w", tailnetID, err)
	}

	var body struct {
		SplitDNSRoutes map[string]json.RawMessage `json:"SplitDNSRoutes"`
	}
	if err := json.Unmarshal(output, &body); err != nil {
		return nil, fmt.Errorf("failed to parse split DNS JSON for %s: %w", tailnetID, err)
	}

	domains := make([]string, 0, len(body.SplitDNSRoutes))
	for domain := range body.SplitDNSRoutes {
		domains = append(domains, domain)
	}
	sort.Strings(domains)
	return domains, nil
}

// StartDaemon launches tailscaled inside a network namespace.
// It uses cmd.Start() to avoid blocking and writes the PID to a file.
func StartDaemon(tailnetID string, namespaceName string, allowUnprotected bool) error {
	return NewRealManager().Start(tailnetID, namespaceName, allowUnprotected)
}

// Start launches tailscaled inside a network namespace.
// Start returns before the child exits, and it writes the process identifier to a file.
func (m *RealManager) Start(tailnetID string, namespaceName string, allowUnprotected bool) error {
	stateDir := filepath.Join(m.stateDir(), tailnetID)
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return fmt.Errorf("failed to create state dir: %w", err)
	}

	// A new tailscaled writes its own tables, so the earlier mode check no longer holds.
	m.modeMu.Lock()
	delete(m.modeChecked, namespaceName)
	delete(m.modeMissing, namespaceName)
	m.modeMu.Unlock()

	socketPath := filepath.Join(stateDir, "tailscaled.sock")
	// Remove stale socket from previous run
	os.Remove(socketPath)
	stateFile := filepath.Join(stateDir, "tailscaled.state")

	// Launch tailscaled through the hydrascale __nsdaemon helper, which mounts a
	// per-namespace overlay on /etc first. tailscaled replaces /etc/resolv.conf
	// via rename; a single-file bind-mount can't contain that, so writes would
	// otherwise land in the host's shared /etc and replace the DNS configuration
	// of the host. The overlay
	// keeps every /etc write namespace-local. See issue #28.
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("cannot locate hydrascale binary: %w", err)
	}
	etcUpper := filepath.Join(stateDir, "etc-upper")
	etcWork := filepath.Join(stateDir, "etc-work")
	// The helper writes this file when the overlay mount fails, so remove the record of
	// the previous launch. A record that stays behind reports a failure that is over.
	unprotectedFile := m.unprotectedFilePath(tailnetID)
	if err := os.Remove(unprotectedFile); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove the DNS protection record for %s: %w", tailnetID, err)
	}
	args := []string{
		"netns", "exec", namespaceName,
		self, "__nsdaemon",
		"--etc-upper", etcUpper,
		"--etc-work", etcWork,
		"--unprotected-file", unprotectedFile,
	}
	if allowUnprotected {
		args = append(args, "--allow-unprotected")
	}
	args = append(args,
		"--",
		"tailscaled",
		"--state="+stateFile,
		"--socket="+socketPath,
		"--statedir="+stateDir,
		// The host sends inbound UDP for this port to the namespace, so a peer reaches
		// tailscaled without a hole that its own packets opened. See issue #404.
		"--port="+strconv.Itoa(namespaces.ListenPort(namespaces.VethIndex(namespaceName))),
	)

	// Kill any existing daemon before starting a new one
	m.cleanupExistingDaemon(tailnetID)

	// Setpgid detaches the process group; Pdeathsig ensures tailscaled
	// is killed if hydrascale dies unexpectedly (e.g. SIGKILL).
	child, err := m.starter().Start(execx.Spec{
		Name: "ip",
		Args: args,
		Env:  minimalChildEnv(m.FirewallBackend),
		SysProcAttr: &syscall.SysProcAttr{
			Setpgid:   true,
			Pdeathsig: syscall.SIGTERM,
		},
	})
	if err != nil {
		return fmt.Errorf("failed to start tailscaled in namespace %q: %w", namespaceName, err)
	}

	// Write PID file
	pidPath := filepath.Join(stateDir, "tailscaled.pid")
	pid := child.Pid()
	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(pid)), 0600); err != nil {
		// Kill the process if we can't track it
		child.Kill()
		return fmt.Errorf("failed to write PID file: %w", err)
	}

	// Release the process so it doesn't become a zombie
	go child.Wait()

	log.Printf("tailscaled started in namespace %q (PID %d)", namespaceName, pid)
	return nil
}

// removePIDFile removes the PID file and returns the failure.
// removePIDFile returns nil when the file is already gone. A PID file that stays holds a
// number that the operating system can give to another process, and the next stop then
// sends SIGTERM to that process. See issue #69.
func removePIDFile(pidPath string) error {
	if err := os.Remove(pidPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove the PID file %s: %w", pidPath, err)
	}
	return nil
}

// StopDaemon stops the tailscaled process for a specific tailnet.
// It reads the PID file, validates the process, sends SIGTERM, and waits.
// StopDaemon returns the failure of the PID file removal together with the failure of the
// step that ran before it.
func StopDaemon(namespaceName string, tailnetID string) error {
	return NewRealManager().Stop(namespaceName, tailnetID)
}

// Stop stops the tailscaled process of a tailnet.
// Stop returns the failure of the PID file removal together with the failure of the step
// that ran before it.
func (m *RealManager) Stop(namespaceName string, tailnetID string) error {
	stateDir := filepath.Join(m.stateDir(), tailnetID)
	pidPath := filepath.Join(stateDir, "tailscaled.pid")

	pidData, err := os.ReadFile(pidPath)
	if err != nil {
		if os.IsNotExist(err) {
			// No PID file means daemon is already stopped
			log.Printf("tailscaled for %s already stopped (no PID file)", tailnetID)
			return nil
		}
		return fmt.Errorf("failed to read PID file for %s: %w", tailnetID, err)
	}

	pid, err := strconv.Atoi(strings.TrimSpace(string(pidData)))
	if err != nil {
		return fmt.Errorf("invalid PID in file for %s: %w", tailnetID, err)
	}

	switch readPIDState(pid) {
	case pidExited:
		// systemd sends SIGTERM to every process of the control group, so tailscaled
		// exits before this path runs. That is a stop, not a stale PID file.
		log.Printf("tailscaled for %s already stopped (PID %d exited)", tailnetID, pid)
		return removePIDFile(pidPath)
	case pidIsOtherProcess:
		return errors.Join(
			fmt.Errorf("stale PID %d for %s (process is not tailscaled)", pid, tailnetID),
			removePIDFile(pidPath))
	}

	proc, err := os.FindProcess(pid)
	if err != nil {
		return errors.Join(
			fmt.Errorf("process %d not found for %s: %w", pid, tailnetID, err),
			removePIDFile(pidPath))
	}

	// Send SIGTERM for graceful shutdown
	if err := proc.Signal(syscall.SIGTERM); err != nil {
		return errors.Join(
			fmt.Errorf("failed to send SIGTERM to %d: %w", pid, err),
			removePIDFile(pidPath))
	}

	// Wait up to 5 seconds for graceful shutdown
	deadline := time.After(5 * time.Second)
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()

	for {
		select {
		case <-deadline:
			// Force kill
			var errs []error
			if err := proc.Signal(syscall.SIGKILL); err != nil {
				errs = append(errs, fmt.Errorf("failed to send SIGKILL to %d: %w", pid, err))
			}
			errs = append(errs, removePIDFile(pidPath))
			log.Printf("tailscaled for %s force-killed (PID %d)", tailnetID, pid)
			return errors.Join(errs...)
		case <-tick.C:
			// Check if process is still running
			if err := proc.Signal(syscall.Signal(0)); err != nil {
				// Process is gone
				log.Printf("tailscaled for %s stopped (PID %d)", tailnetID, pid)
				return removePIDFile(pidPath)
			}
		}
	}
}

// CheckHealth returns the BackendState of the tailscaled daemon in a namespace.
// It returns an error when the daemon does not answer a status query within the timeout.
func CheckHealth(namespaceName string, tailnetID string) (string, error) {
	return NewRealManager().CheckHealth(namespaceName, tailnetID)
}

// CheckHealth returns the BackendState that `tailscale status --json` reports.
// A tailscaled that answers is alive, whatever its state: a logged-out tailscaled answers
// with NeedsLogin. CheckHealth returns an error when the query fails or the output is not
// JSON, and only then does the caller treat the process as down.
func (m *RealManager) CheckHealth(namespaceName string, tailnetID string) (string, error) {
	socketPath := m.socketPath(tailnetID)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	output, err := m.runner().Run(ctx, "ip", "netns", "exec", namespaceName,
		"tailscale", "--socket="+socketPath, "status", "--json")
	if err != nil {
		return "", fmt.Errorf("health check failed for %s: %w", tailnetID, err)
	}

	var result struct {
		BackendState string `json:"BackendState"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		return "", fmt.Errorf("invalid status JSON for %s: %w", tailnetID, err)
	}

	if result.BackendState == "Running" {
		m.checkTailscaledMode(namespaceName, tailnetID)
	}
	return result.BackendState, nil
}

// tailscaledChainPrefix starts the name of each chain that tailscaled writes. Both modes
// of tailscaled use the tables "filter" and "nat" and the chains "ts-input", "ts-forward",
// and "ts-postrouting", so only the expressions of the rules tell the modes apart.
const tailscaledChainPrefix = "ts-"

// tailscaledModeMisses is the count of Running checks in a row that must find no chain of
// tailscaled before the daemon records access.tailscaled_mode.
const tailscaledModeMisses = 3

// nsRunner runs each command inside a network namespace.
type nsRunner struct {
	inner execx.Runner
	ns    string
}

func (n nsRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	full := append([]string{"netns", "exec", n.ns, name}, args...)
	return n.inner.Run(ctx, "ip", full...)
}

// checkTailscaledMode reads the tables of a namespace once per start of tailscaled. Start
// clears the result of the namespace, so a restarted tailscaled gets a new check. With the backend
// nftables, it records access.tailscaled_mode when tailscaled did not write its rules in nftables.
// It only reads and only records: the table of the daemon does not depend on the mode of
// tailscaled, so the start continues. See decision 6 of issue #490.
// tailscaled writes its tables after it reaches the state Running, so CheckHealth calls
// this method then and not at the start of the process.
func (m *RealManager) checkTailscaledMode(namespaceName, tailnetID string) {
	if m.FirewallBackend != "nftables" {
		return
	}
	m.modeMu.Lock()
	if m.modeChecked[namespaceName] {
		m.modeMu.Unlock()
		return
	}
	m.modeMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, rs, err := nftables.ListRuleset(ctx, nsRunner{inner: m.runner(), ns: namespaceName})
	if err != nil {
		// Do not mark the namespace as checked: the next health check tries again.
		log.Printf("cannot read the nft tables of %s: %v", namespaceName, err)
		return
	}
	// tailscaled in the mode iptables-nft writes the targets MARK and MASQUERADE as xt
	// expressions. In the mode nftables it writes native expressions.
	var written, viaXT bool
	for _, r := range rs.Rules {
		if !strings.HasPrefix(r.Chain, tailscaledChainPrefix) {
			continue
		}
		written = true
		viaXT = viaXT || r.UsesXT()
	}

	m.modeMu.Lock()
	if m.modeChecked == nil {
		m.modeChecked = map[string]bool{}
		m.modeMissing = map[string]int{}
	}
	if written && !viaXT {
		m.modeChecked[namespaceName] = true
		m.modeMu.Unlock()
		return
	}
	// tailscaled can report Running before it writes its chains. A read that finds no
	// chain counts as a miss, and the event needs the misses of consecutive checks.
	if !written {
		m.modeMissing[namespaceName]++
		if m.modeMissing[namespaceName] < tailscaledModeMisses {
			m.modeMu.Unlock()
			return
		}
	}
	m.modeChecked[namespaceName] = true
	m.modeMu.Unlock()

	reason := "tailscaled wrote no rule in a chain that starts with ts-"
	if viaXT {
		reason = "tailscaled wrote its rules through iptables-nft"
	}
	var found []string
	for _, t := range rs.Tables {
		found = append(found, t.Family+" "+t.Name)
	}
	if m.OnEvent == nil {
		return
	}
	list := "none"
	if len(found) > 0 {
		list = strings.Join(found, ", ")
	}
	m.OnEvent("access.tailscaled_mode", tailnetID, fmt.Sprintf(
		"%s in namespace %s; tables found: %s", reason, namespaceName, list))
}

// minimalChildEnv returns the environment of a child process of the daemon.
// The daemon holds an auth key in HYDRASCALE_AUTHKEY_<ID> for each tailnet that uses
// one. A child that inherits the complete environment carries the key of every tailnet
// into /proc/<pid>/environ. See SA-20.
// With the backend "nftables", the environment also holds TS_DEBUG_FIREWALL_MODE=nftables.
func minimalChildEnv(backend string) []string {
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
	}
	if backend == "nftables" {
		env = append(env, "TS_DEBUG_FIREWALL_MODE=nftables")
	}
	return env
}

// buildTailscaleUpArgs constructs the argument list for `tailscale up`.
// When controlURL is non-empty, --login-server is appended (for Headscale).
func buildTailscaleUpArgs(socketPath, controlURL, authKeyFile string) []string {
	// --accept-dns=true is required so tailscaled enables its MagicDNS proxy
	// at 100.100.100.100:53 inside the namespace. The hostaccess forwarder
	// routes per-tailnet queries to that endpoint via DNAT on the veth.
	args := []string{"tailscale", "--socket=" + socketPath, "up", "--accept-dns=true"}
	// `tailscale up` reads the auth key from the --auth-key flag, NOT from the
	// TS_AUTHKEY environment variable (that is consumed by tailscaled, not the
	// CLI) — passing it via the env makes `up` fall back to interactive login
	// and time out. The file: form keeps the key out of argv (ps) and the
	// environment. See issue #31.
	if authKeyFile != "" {
		args = append(args, "--auth-key=file:"+authKeyFile)
	}
	if controlURL != "" {
		args = append(args, "--login-server="+controlURL)
	}
	return args
}

// AuthorizeDaemon waits for the tailscaled socket to become available,
// then runs tailscale up with the provided auth key.
func AuthorizeDaemon(tailnetID, nsName, authKey, controlURL string) error {
	return NewRealManager().AuthorizeDaemon(tailnetID, nsName, authKey, controlURL)
}

// AuthorizeDaemon waits for the tailscaled socket to become available,
// then runs tailscale up with the provided auth key. It runs no tailscale up for a
// tailscaled that holds a login already.
func (m *RealManager) AuthorizeDaemon(tailnetID, nsName, authKey, controlURL string) error {
	socketPath := m.socketPath(tailnetID)

	// Poll for socket existence (up to 30s, 500ms intervals)
	deadline := time.After(30 * time.Second)
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()

	socketReady := false
	for !socketReady {
		select {
		case <-deadline:
			return fmt.Errorf("timeout waiting for tailscaled socket for %s", tailnetID)
		case <-tick.C:
			if _, err := os.Stat(socketPath); err == nil {
				socketReady = true
			}
		}
	}

	// A tailscaled that holds a login restores it from the state file, and it then needs no
	// `tailscale up`. That command fails when the operator set a preference that the command
	// does not name, for example --accept-routes. `tailscale set` changes one preference.
	loggedIn := m.restoresLogin(tailnetID, nsName, tick.C)

	// Run tailscale up with auth key
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if loggedIn {
		output, err := m.runner().Run(ctx, "ip", "netns", "exec", nsName,
			"tailscale", "--socket="+socketPath, "set", "--accept-dns=true")
		if err != nil {
			return fmt.Errorf("tailscale set --accept-dns=true failed for %s: %v (%s)",
				tailnetID, err, strings.TrimSpace(string(output)))
		}
		log.Printf("Tailnet %s in namespace %s holds a login already", tailnetID, nsName)
		return nil
	}

	// tailscale up takes the key from --auth-key, not TS_AUTHKEY. Stage it in a
	// 0600 temp file under the (root-only) state dir and pass --auth-key=file:<path>
	// so the secret never appears in argv or the environment. See issue #31.
	var authKeyFile string
	if authKey != "" {
		authKeyFile = filepath.Join(m.stateDir(), tailnetID, "authkey")
		f, err := os.OpenFile(authKeyFile, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
		if err != nil {
			return fmt.Errorf("stage auth key for %s: %w", tailnetID, err)
		}
		defer os.Remove(authKeyFile)
		if _, err := f.WriteString(authKey); err != nil {
			f.Close()
			return fmt.Errorf("write auth key for %s: %w", tailnetID, err)
		}
		f.Close()
	}

	tsArgs := buildTailscaleUpArgs(socketPath, controlURL, authKeyFile)
	cmdArgs := append([]string{"netns", "exec", nsName}, tsArgs...)
	output, err := m.runner().Run(ctx, "ip", cmdArgs...)
	if err != nil {
		// Redact auth key from error output to prevent leaking it in logs
		sanitized := strings.ReplaceAll(string(output), authKey, "[REDACTED]")
		return fmt.Errorf("tailscale up failed for %s: %v (%s)", tailnetID, err, sanitized)
	}

	log.Printf("Authorized tailnet %s in namespace %s", tailnetID, nsName)
	return nil
}

// restoresLogin reports whether the tailscaled of a tailnet reaches the state Running with
// the login of its state file. A tailscaled that just started reports NoState or Starting,
// so restoresLogin reads the state again on each tick, for 20 ticks at most. Each other
// state needs a login or an operator, and the result is then false.
func (m *RealManager) restoresLogin(tailnetID, nsName string, tick <-chan time.Time) bool {
	for range 20 {
		state, err := m.CheckHealth(nsName, tailnetID)
		if err == nil && state != "NoState" && state != "Starting" {
			return state == "Running"
		}
		<-tick
	}
	return false
}

// RefreshDNSConfigIfReady forces tailscaled to re-initialize its DNS configuration
// by toggling --accept-dns off and back on. This is required after a daemon
// restart from an existing state file: tailscaled caches its resolver chain
// in memory and does not re-read /etc/resolv.conf on startup. If the previous
// chain was wedged (e.g. only contained 100.100.100.100, which tailscaled
// filters as a self-loop), the MagicDNS proxy returns SERVFAIL for every
// query — including names it could answer locally from the peer table.
//
// The off→on transition causes tailscaled to rebuild the resolver chain from
// the current namespace resolv.conf, picking up real upstreams and unwedging
// the proxy. The toggle only produces a real teardown/rebuild once the
// backend is in the Running state; if we fire it earlier, the pref changes
// just become the initial prefs applied when the netmap eventually arrives,
// and no DNS rebuild happens. So read BackendState first.
func RefreshDNSConfigIfReady(tailnetID, nsName string) (bool, error) {
	return NewRealManager().RefreshDNSConfigIfReady(tailnetID, nsName)
}

// RefreshDNSConfigIfReady refreshes the DNS configuration of a tailnet, and it returns
// whether it did. See the note on the package function.
// tailnetID names the tailnet and nsName names its namespace.
// RefreshDNSConfigIfReady reads the socket and the backend state one time, and it returns
// false when the socket is absent or the state is not Running. It never waits inside the
// call, because the reconciler applies the actions of a tick in sequence, and a wait of one
// tailnet holds every other tailnet. The reconciler plans the action again on the next
// tick. Issue #223 names the defect.
// RefreshDNSConfigIfReady returns an error when a command of the refresh fails.
func (m *RealManager) RefreshDNSConfigIfReady(tailnetID, nsName string) (bool, error) {
	socketPath := m.socketPath(tailnetID)

	// StartDaemon is non-blocking, therefore the socket of a daemon that just started is
	// absent for a short time.
	if _, err := os.Stat(socketPath); err != nil {
		return false, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	output, err := m.runner().Run(ctx, "ip", "netns", "exec", nsName,
		"tailscale", "--socket="+socketPath, "status", "--json")
	cancel()
	// A command that fails reads a daemon that does not answer yet, which is the same
	// state as a backend that is not Running. The next tick reads the state again.
	if err != nil {
		return false, nil
	}
	var s struct {
		BackendState string `json:"BackendState"`
	}
	if json.Unmarshal(output, &s) != nil {
		return false, nil
	}
	if s.BackendState != "Running" {
		return false, nil
	}

	// The flip-flop runs against a stable, connected daemon.
	for _, val := range []string{"false", "true"} {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		output, err := m.runner().Run(ctx, "ip", "netns", "exec", nsName,
			"tailscale", "--socket="+socketPath, "set", "--accept-dns="+val)
		cancel()
		if err != nil {
			return false, fmt.Errorf("tailscale set --accept-dns=%s failed for %s: %v (%s)",
				val, tailnetID, err, strings.TrimSpace(string(output)))
		}
	}

	log.Printf("Refreshed DNS config for tailnet %s (accept-dns flip-flop)", tailnetID)
	return true, nil
}

// SocketPath returns the tailscaled socket path for a given tailnet.
func SocketPath(tailnetID string) string {
	return filepath.Join(DefaultStateDir, tailnetID, "tailscaled.sock")
}

// ResolvConfPath returns the resolv.conf that the tailscaled of a tailnet writes into the
// upper directory of its /etc overlay. `hydrascale exec` reads the file from this path.
func ResolvConfPath(tailnetID string) string {
	return filepath.Join(DefaultStateDir, tailnetID, "etc-upper", "resolv.conf")
}

// cleanupExistingDaemon kills any running tailscaled for a tailnet before
// starting a new one. Prevents orphan accumulation on restarts.
func (m *RealManager) cleanupExistingDaemon(tailnetID string) {
	stateDir := filepath.Join(m.stateDir(), tailnetID)
	pidPath := filepath.Join(stateDir, "tailscaled.pid")

	pidData, err := os.ReadFile(pidPath)
	if err != nil {
		return // no PID file, nothing to clean up
	}

	pid, err := strconv.Atoi(strings.TrimSpace(string(pidData)))
	if err != nil {
		os.Remove(pidPath)
		return
	}

	if !validatePID(pid) {
		os.Remove(pidPath)
		return
	}

	proc, err := os.FindProcess(pid)
	if err != nil {
		os.Remove(pidPath)
		return
	}

	log.Printf("Cleaning up existing tailscaled for %s (PID %d)", tailnetID, pid)
	proc.Signal(syscall.SIGTERM)

	// Wait up to 3 seconds for it to die
	deadline := time.After(3 * time.Second)
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-deadline:
			proc.Signal(syscall.SIGKILL)
			os.Remove(pidPath)
			return
		case <-tick.C:
			if err := proc.Signal(syscall.Signal(0)); err != nil {
				os.Remove(pidPath)
				return
			}
		}
	}
}

// pidState names what a PID identifies now.
type pidState int

const (
	// pidIsTailscaled means the PID identifies a tailscaled process.
	pidIsTailscaled pidState = iota
	// pidExited means the PID identifies no process.
	pidExited
	// pidIsOtherProcess means the PID identifies a process that is not tailscaled.
	pidIsOtherProcess
)

// readPIDState returns the state of a PID from /proc/<pid>/cmdline.
// A missing /proc entry is a process that exited, which is the normal result of a stop.
// Any other read failure counts as another process, because the caller must not send a
// signal to a PID that it cannot identify.
func readPIDState(pid int) pidState {
	cmdlinePath := fmt.Sprintf("/proc/%d/cmdline", pid)
	data, err := os.ReadFile(cmdlinePath)
	if err != nil {
		if os.IsNotExist(err) {
			return pidExited
		}
		return pidIsOtherProcess
	}
	if strings.Contains(string(data), "tailscaled") {
		return pidIsTailscaled
	}
	return pidIsOtherProcess
}

// validatePID reports whether a PID identifies a tailscaled process.
func validatePID(pid int) bool {
	return readPIDState(pid) == pidIsTailscaled
}
