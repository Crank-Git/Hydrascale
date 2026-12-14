package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"hydrascale/internal/api"
	"hydrascale/internal/config"
	"hydrascale/internal/daemon"
	"hydrascale/internal/dns"
	"hydrascale/internal/execx"
	"hydrascale/internal/hostaccess"
	"hydrascale/internal/namespaces"
	"hydrascale/internal/reconciler"
	"hydrascale/internal/routing"
	"hydrascale/internal/secrets"
	"hydrascale/internal/tui"
)

var cfgFile string

// version is the Hydrascale version, injected at release time via
// -ldflags "-X main.version=<tag>". "dev" for source/local builds.
var version = "dev"

// systemdUnit is the canonical content of /etc/systemd/system/hydrascale.service
// written by `hydrascale install`. Must stay byte-identical to
// contrib/hydrascale.service — enforced by TestSystemdUnitMatchesContrib.
//
//go:embed hydrascale.service
var systemdUnit string

func main() {
	if err := rootCommand().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(exitCode(err))
	}
}

// rootCommand returns the root command with every sub-command attached.
// A test reads it to check that the binary holds a sub-command.
func rootCommand() *cobra.Command {
	var rootCmd = &cobra.Command{
		Use:     "hydrascale",
		Version: version,
		Short:   "Hydrascale - Run multiple Tailscale tailnets simultaneously",
		Long: `Hydrascale is a Linux-only Go service that lets a single user run
multiple Tailscale tailnets simultaneously by using network namespaces for isolation.

Declare your desired state in a YAML config file and Hydrascale continuously
reconciles toward it. GitOps for tailnets.`,
		Run: func(cmd *cobra.Command, args []string) {
			cmd.Help()
		},
	}

	rootCmd.PersistentFlags().StringVar(&cfgFile, "config", "", "config file (default is "+config.DefaultConfigPath+")")

	rootCmd.AddCommand(initCmd())
	rootCmd.AddCommand(nsDaemonCmd())
	rootCmd.AddCommand(nsExecCmd())
	rootCmd.AddCommand(addCmd())
	rootCmd.AddCommand(removeCmd())
	rootCmd.AddCommand(listCmd())
	rootCmd.AddCommand(switchCmd())
	rootCmd.AddCommand(serveCmd())
	rootCmd.AddCommand(diffCmd())
	rootCmd.AddCommand(applyCmd())
	rootCmd.AddCommand(statusCmd())
	rootCmd.AddCommand(execCmd())
	rootCmd.AddCommand(pingCmd())
	rootCmd.AddCommand(sshCmd())
	rootCmd.AddCommand(tailscaleCmd())
	rootCmd.AddCommand(tuiCmd())
	rootCmd.AddCommand(wrapCmd())
	rootCmd.AddCommand(envCmd())
	rootCmd.AddCommand(installCmd())
	rootCmd.AddCommand(uninstallCmd())
	rootCmd.AddCommand(skillsCmd())
	rootCmd.AddCommand(versionCmd())

	return rootCmd
}

func versionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the Hydrascale version",
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Println("hydrascale", version)
		},
	}
}

// backendStatePath is the file in the state directory of the daemon that names the backend
// that wrote the rules last.
const backendStatePath = "/var/lib/hydrascale/firewall-backend"

func configPath() string {
	if cfgFile != "" {
		return cfgFile
	}
	return config.DefaultConfigPath
}

// migrateAuthKeys moves the auth keys of the configuration file at cfgPath into the
// secrets file. It calls record once for each moved tailnet, with the tailnet ID and
// never the key, and it writes one line to out.
// When the move fails, the configuration file stays unchanged, migrateAuthKeys calls
// record once with the failure, and it returns the error. The error never holds a key.
func migrateAuthKeys(cfgPath string, record func(eventType, tailnetID, message string), out io.Writer) error {
	ids, err := config.MigrateAuthKeys(cfgPath)
	if err != nil {
		record("config.auth_key_move_failed", "", err.Error())
		return err
	}
	for _, id := range ids {
		record("config.auth_key_moved", id, "the auth key moved from the configuration file to the secrets file")
	}
	if len(ids) > 0 {
		fmt.Fprintf(out, "Moved the auth keys of %d tailnets to the secrets file\n", len(ids))
	}
	return nil
}

// removeSecretsEntry deletes the secrets entry of a removed tailnet. It calls record once,
// with the tailnet ID and never a credential, and it writes one line to out on success.
// A failure does not stop the caller from removing the namespace: the caller returns the
// error after it.
func removeSecretsEntry(path, id string, record func(eventType, tailnetID, message string), out io.Writer) error {
	removed, err := secrets.RemoveTailnet(path, id)
	if err != nil {
		err = fmt.Errorf("failed to remove the secrets entry of tailnet %s: %w", id, err)
		record("secrets.entry_remove_failed", id, err.Error())
		return err
	}
	if removed {
		record("secrets.entry_removed", id, "the secrets entry of the tailnet is removed")
		fmt.Fprintf(out, "Removed the secrets entry of tailnet %s\n", id)
	}
	return nil
}

func loadConfig() (*config.Config, error) {
	path := configPath()
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return config.DefaultConfig(), nil
	}
	return config.LoadConfig(path)
}

func newReconciler() *reconciler.Reconciler {
	cfg, err := loadConfig()
	if err != nil {
		log.Fatalf("failed to load config: %v", err)
	}
	r, _, _ := buildReconciler(cfg, cfg.InfraSubnet, 10*time.Second, nil)
	return r
}

// buildReconciler returns the Reconciler and the two managers that every command builds.
// It reads the key firewall_backend once and gives the value to the managers and to the
// Reconciler, so that apply, remove, init and serve write the rules of one backend.
func buildReconciler(cfg *config.Config, infraSubnet string, interval time.Duration, ha *hostaccess.Manager) (*reconciler.Reconciler, *namespaces.RealManager, *daemon.RealManager) {
	backend := cfg.EffectiveFirewallBackend()
	ns := namespaces.NewRealManager()
	ns.FirewallBackend = backend
	dm := daemon.NewRealManager()
	dm.FirewallBackend = backend
	r := reconciler.New(configPath(), ns, dm, routing.NewRealManager(), interval, ha, infraSubnet,
		reconciler.WithFirewallBackend(backend))
	r.SetBackendStatePath(backendStatePath)
	return r, ns, dm
}

// --- Declarative commands ---

// splitActions separates the actions that change the host from the actions that the
// reconciler emits on every cycle. See reconciler.ActionType.IsPeriodicSync.
func splitActions(actions []reconciler.Action) (changing, periodic []reconciler.Action) {
	for _, a := range actions {
		if a.Type.IsPeriodicSync() {
			periodic = append(periodic, a)
			continue
		}
		changing = append(changing, a)
	}
	return changing, periodic
}

// writeActionReport writes what would change. `chains` holds each difference in the local
// rule chains, `heading` names the report and `none` names the result for a host that
// needs no change.
//
// The report counts the periodic actions apart. Each one holds its own comparison, so it
// changes nothing on a host that already matches, and a report that counts it states a
// change that would not happen. See issue #274.
//
// The report counts each chain difference as a change. A tick writes the chains apart from
// the namespace actions, and a report without them stated no change on a host that held
// no chain. See issue #407.
func writeActionReport(w io.Writer, actions []reconciler.Action, chains []string, heading, none string) {
	changing, periodic := splitActions(actions)

	if len(changing)+len(chains) == 0 {
		fmt.Fprintln(w, none)
	} else {
		fmt.Fprintf(w, heading+"\n", len(changing)+len(chains))
		for _, a := range changing {
			fmt.Fprintf(w, "  %s\n", a)
		}
		for _, c := range chains {
			fmt.Fprintf(w, "  %s\n", c)
		}
	}

	if len(periodic) > 0 {
		fmt.Fprintf(w, "\nThe daemon runs %d periodic sync action(s) on each cycle. Each one\n"+
			"compares the host against the desired set and writes only a difference:\n", len(periodic))
		for _, a := range periodic {
			fmt.Fprintf(w, "  %s\n", a)
		}
	}
}

func diffCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "diff",
		Short: "Show what would change without applying",
		RunE: func(cmd *cobra.Command, args []string) error {
			r := newReconciler()
			desired, err := r.DesiredState()
			if err != nil {
				return err
			}
			actual, err := r.ActualState()
			if err != nil {
				return err
			}
			chains, err := r.AccessDiff()
			if err != nil {
				return fmt.Errorf("read the local rule chains: %w", err)
			}
			writeActionReport(cmd.OutOrStdout(), r.Diff(desired, actual), chains,
				"%d action(s) needed:",
				"No changes needed. Desired state matches actual state.")
			return nil
		},
	}
}

func applyCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "apply",
		Short: "Apply config changes (one-shot reconciliation)",
		RunE: func(cmd *cobra.Command, args []string) error {
			dryRun, _ := cmd.Flags().GetBool("dry-run")

			if dryRun {
				// Dry run: show diff without applying
				r := newReconciler()
				desired, err := r.DesiredState()
				if err != nil {
					return err
				}
				actual, err := r.ActualState()
				if err != nil {
					return err
				}
				chains, err := r.AccessDiff()
				if err != nil {
					return fmt.Errorf("read the local rule chains: %w", err)
				}
				writeActionReport(cmd.OutOrStdout(), r.Diff(desired, actual), chains,
					"%d action(s) would be taken (dry run):",
					"No changes needed (dry run).")
				return nil
			}

			r := newReconciler()
			r.ResetAllErrors()
			return r.Reconcile()
		},
	}
	cmd.Flags().Bool("dry-run", false, "Show planned actions without executing")
	return cmd
}

func statusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show desired vs actual state for all tailnets",
		RunE: func(cmd *cobra.Command, args []string) error {
			// Try live data from running daemon first
			client := api.NewClient(api.DefaultSocketPath)
			if client.IsAvailable() {
				resp, err := client.Status()
				if err == nil {
					printStatusTable(resp.Desired, resp.Actual, resp.ErrorStates, resp.LastErrors, resp.PausedStates)
					return nil
				}
				// Fall through to standalone mode if API call fails
			}

			// Standalone mode: read config and inspect live state directly
			r := newReconciler()
			desired, err := r.DesiredState()
			if err != nil {
				return err
			}
			actual, err := r.ActualState()
			if err != nil {
				return err
			}

			printStatusTable(desired, actual, r.ErrorStates(), r.LastErrors(), r.PausedStates())
			return nil
		},
	}
}

func printStatusTable(
	desired map[string]config.Tailnet,
	actual map[string]*reconciler.TailnetState,
	errorStates map[string]bool,
	lastErrors map[string]string,
	pausedStates map[string]bool,
) {
	if len(desired) == 0 && len(actual) == 0 {
		fmt.Println("No tailnets configured.")
		return
	}

	fmt.Println("Tailnet Status:")
	fmt.Printf("  %-20s %-12s %-22s %-18s %-12s %s\n", "ID", "ALIAS", "NAMESPACE", "DAEMON", "STATE", "ERROR")
	fmt.Printf("  %-20s %-12s %-22s %-18s %-12s %s\n", "----", "-----", "---------", "------", "-----", "-----")

	for id := range desired {
		nsName := namespaces.GetNamespaceName(id)
		// A tailnet that holds no alias keeps the column aligned with a dash.
		alias := desired[id].Alias
		if alias == "" {
			alias = "-"
		}
		daemonStatus := "unknown"
		state := "desired"

		if s, ok := actual[id]; ok {
			if s.DaemonHealthy {
				daemonStatus = healthWord(s)
				state = "running"
				if daemonStatus != "healthy" {
					state = "degraded"
				}
			} else {
				daemonStatus = "down"
				state = "degraded"
			}
		} else {
			daemonStatus = "absent"
			state = "pending"
		}

		if errorStates[id] {
			state = "ERROR"
		}

		if pausedStates[id] {
			state = "paused"
			daemonStatus = "stopped"
		}

		errMsg := ""
		if le, ok := lastErrors[id]; ok && le != "" {
			errMsg = le
		}

		fmt.Printf("  %-20s %-12s %-22s %-18s %-12s %s\n", id, alias, nsName, daemonStatus, state, errMsg)
	}

	// Show extra tailnets not in config. The configuration file declares no such tailnet,
	// therefore it holds no alias either.
	for id, s := range actual {
		if _, wanted := desired[id]; !wanted {
			fmt.Printf("  %-20s %-12s %-22s %-18s %-12s\n", id, "-", s.NsName, "orphan", "removing")
		}
	}
}

// --- Imperative commands (wrappers around config edit + reconcile) ---

func addCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "add <id>",
		Short: "Add a new tailnet",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			tailnetID := args[0]
			path := configPath()

			cfg, err := loadConfig()
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			// The check reads the alias as well as the ID. A tailnet whose ID is the alias
			// of another tailnet makes the file unreadable, and every later command then
			// fails on the load.
			if existing, err := cfg.ResolveTailnetRef(tailnetID); err == nil {
				if existing == tailnetID {
					return fmt.Errorf("tailnet %s already exists", tailnetID)
				}
				return fmt.Errorf("%s is the alias of the tailnet %s, so no tailnet takes it as an ID", tailnetID, existing)
			}

			cfg.Tailnets = append(cfg.Tailnets, config.Tailnet{ID: tailnetID})
			if err := config.SaveConfig(path, cfg); err != nil {
				return fmt.Errorf("failed to save config: %w", err)
			}

			fmt.Printf("Added tailnet %s to config. Reconciling...\n", tailnetID)
			r := newReconciler()
			return r.Reconcile()
		},
	}
}

func removeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "remove <id>",
		Short: "Remove a tailnet",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path := configPath()

			cfg, err := loadConfig()
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			tailnetID, err := cfg.ResolveTailnetRef(args[0])
			if err != nil {
				return err
			}

			// ResolveTailnetRef returned this ID from the same slice, therefore the loop
			// always finds it.
			for i, tn := range cfg.Tailnets {
				if tn.ID == tailnetID {
					cfg.Tailnets = append(cfg.Tailnets[:i], cfg.Tailnets[i+1:]...)
					break
				}
			}

			if err := config.SaveConfig(path, cfg); err != nil {
				return fmt.Errorf("failed to save config: %w", err)
			}

			fmt.Printf("Removed tailnet %s from config. Reconciling...\n", tailnetID)
			r := newReconciler()
			secretsErr := removeSecretsEntry(cfg.SecretsFile, tailnetID, r.RecordEvent, os.Stdout)
			if err := r.Reconcile(); err != nil {
				return err
			}
			return secretsErr
		},
	}
}

func listCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List all configured tailnets",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := loadConfig()
			if err != nil {
				return err
			}

			if len(cfg.Tailnets) == 0 {
				fmt.Println("No tailnets configured.")
				return nil
			}

			fmt.Println("Configured tailnets:")
			for _, tn := range cfg.Tailnets {
				extra := ""
				if tn.Alias != "" {
					extra = fmt.Sprintf(" (alias: %s)", tn.Alias)
				}
				if tn.ExitNode != "" {
					extra += fmt.Sprintf(" (exit: %s)", tn.ExitNode)
				}
				fmt.Printf("  - %s%s\n", tn.ID, extra)
			}
			return nil
		},
	}
}

func switchCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "switch <id>",
		Short: "Print the namespace name for a tailnet (changes no state)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := loadConfig()
			if err != nil {
				return err
			}

			tailnetID, err := cfg.ResolveTailnetRef(args[0])
			if err != nil {
				return err
			}

			// A child process cannot move its parent shell into a namespace.
			// The command therefore prints the routing forms rather than a state change.
			// Both forms reach runInNamespace, which runs ip netns exec, so both need
			// root. See FR-skills-1, FR-skills-2, and FR-skills-37.
			nsName := namespaces.GetNamespaceName(tailnetID)
			fmt.Fprintf(cmd.OutOrStdout(),
				"The tailnet %s uses the namespace %s.\n"+
					"This command changes no state. The shell of the operator stays on the host network.\n"+
					"Two routing forms send work to this tailnet:\n"+
					"  sudo hydrascale exec %s -- <command>\n"+
					"  sudo hydrascale tailscale %s -- <arguments>\n"+
					"Both forms run ip netns exec, which needs root.\n",
				tailnetID, nsName, tailnetID, tailnetID)
			return nil
		},
	}
}

func serveCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "serve",
		Short: "Start Hydrascale in daemon mode (continuous reconciliation)",
		// main prints the error once, so cobra prints none.
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Cobra parsed the arguments already. A runtime failure is not a usage mistake, so
			// the help text would only bury the reason in the journal.
			cmd.SilenceUsage = true
			cfg, err := loadConfig()
			if err != nil {
				return configError(err)
			}

			// The preflight check of the nftables backend runs before any other work, so a
			// refused start leaves no listener and no namespace behind.
			if err := checkFirewallBackend(cmd.Context(), cfg, execx.OSRunner{}); err != nil {
				return err
			}

			// The daemon starts when the secrets file is absent or unreadable. Upstream
			// policy control is then unavailable. The message names the reason and it
			// never holds a credential value. See FR-fix-17.
			if store, err := secrets.Load(cfg.SecretsFile); err != nil {
				fmt.Fprintf(os.Stderr, "Secrets file refused: %v (starting without upstream policy control)\n", err)
			} else if len(store.Tailnets) == 0 {
				fmt.Printf("No credential in %s; upstream policy control is unavailable\n", cfg.SecretsFile)
			} else {
				fmt.Printf("Read credentials for %d tailnets from %s\n", len(store.Tailnets), cfg.SecretsFile)
			}

			// Start DNS forwarder (retained for graceful shutdown)
			bindAddr := cfg.Resolver.BindAddress
			if bindAddr == "" {
				bindAddr = dns.DefaultBindAddress
			}
			forwarder, fwdErr := dns.NewForwarderFromResolvConf(5*time.Second, bindAddr)
			if fwdErr != nil {
				fmt.Fprintf(os.Stderr, "DNS forwarder init warning: %v (starting without DNS)\n", fwdErr)
			} else {
				if err := forwarder.Start(); err != nil {
					fmt.Fprintf(os.Stderr, "DNS forwarder start error: %v\n", err)
				}
			}

			// Set up context with signal handling
			ctx, cancel := context.WithCancel(context.Background())

			// SIGINT/SIGTERM for shutdown
			stopChan := make(chan os.Signal, 1)
			signal.Notify(stopChan, syscall.SIGINT, syscall.SIGTERM)

			// SIGHUP for config reload
			reloadChan := make(chan os.Signal, 1)
			signal.Notify(reloadChan, syscall.SIGHUP)

			interval := cfg.Reconciler.Interval
			if interval == 0 {
				interval = 10 * time.Second
			}

			fmt.Printf("Hydrascale daemon starting (reconcile every %s)...\n", interval)

			var ha *hostaccess.Manager
			dnsMode := cfg.EffectiveHostDNSMode()
			if dnsMode != "" {
				ha = hostaccess.NewManager(dnsMode, "/etc/hosts", cfg.InfraSubnet, cfg.RouteTable)
				if forwarder != nil {
					ha.SetForwarder(forwarder)
				}
			}

			// Both managers and the reconciler read the backend once, here. A change of the
			// key takes effect at the next start.
			r, _, dmManager := buildReconciler(cfg, cfg.InfraSubnet, interval, ha)
			dmManager.OnEvent = r.RecordEvent

			// Set up JSON event logging if configured
			if cfg.EventLog != "" {
				if err := r.SetEventLog(cfg.EventLog); err != nil {
					fmt.Fprintf(os.Stderr, "Event log warning: %v (continuing without file logging)\n", err)
				}
			}

			// A failed move leaves the keys in the configuration file, and the loader still
			// reads them. The daemon therefore reports the error and keeps running.
			if err := migrateAuthKeys(configPath(), r.RecordEvent, os.Stdout); err != nil {
				fmt.Fprintf(os.Stderr, "Auth key migration failed: %v (the keys stay in the configuration file)\n", err)
			}

			// The migration runs before the first reconcile, so the daemon applies the
			// preserving rule set on the first cycle after the upgrade from version 0.9.
			if err := r.MigrateAccess(); err != nil {
				cancel()
				return fmt.Errorf("migrate the access block: %w", err)
			}

			// Start API server
			apiServer := api.NewServer(api.DefaultSocketPath, r)
			apiServer.SetSocketGroup(cfg.SocketGroup)
			apiServer.SetVersion(version)
			if fwdErr == nil {
				apiServer.SetForwarder(forwarder)
			}
			go func() {
				if err := apiServer.Start(); err != nil {
					fmt.Fprintf(os.Stderr, "API server start error: %v\n", err)
				}
			}()

			// The console listener is part of the start. A refused bind address and a
			// port that is in use both stop the daemon, because the operator asked for a
			// console and a daemon that runs without one hides the failure.
			if err := apiServer.StartConsole(cfg.ConsoleEnabled(), cfg.ConsoleBindAddress()); err != nil {
				cancel()
				return fmt.Errorf("start the console listener: %w", err)
			}

			// Handle SIGHUP in a goroutine
			go func() {
				for range reloadChan {
					fmt.Println("Config reload triggered by SIGHUP")
					r.CheckBackendReload()
					if err := r.Reconcile(); err != nil {
						fmt.Fprintf(os.Stderr, "SIGHUP reconcile error: %v\n", err)
					}
				}
			}()

			// Handle stop signals
			go func() {
				<-stopChan
				fmt.Println("\nShutting down Hydrascale...")
				cancel()
			}()

			if err := r.Loop(ctx); err != nil {
				return err
			}

			// Graceful shutdown: stop all daemons
			fmt.Println("Stopping all tailnet daemons...")
			if err := r.Shutdown(); err != nil {
				fmt.Fprintf(os.Stderr, "Shutdown warning: %v\n", err)
			}

			// Stop API server
			shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer shutdownCancel()
			if err := apiServer.Shutdown(shutdownCtx); err != nil {
				fmt.Fprintf(os.Stderr, "API server shutdown warning: %v\n", err)
			}

			// Stop DNS forwarder
			if forwarder != nil {
				if err := forwarder.Stop(); err != nil {
					fmt.Fprintf(os.Stderr, "DNS forwarder shutdown warning: %v\n", err)
				}
			}

			// Close event log
			r.Close()

			fmt.Println("Hydrascale stopped.")
			return nil
		},
	}
}

// resolveRef returns the tailnet ID that ref names. ref is an ID or an alias.
// The commands exec, ping, ssh, tailscale, wrap and env call resolveRef, so that an alias
// reaches the tailnet that the ID reaches.
// When the configuration names no match, resolveRef returns ref unchanged. These commands
// read no configuration file before the alias, therefore each one still reaches a
// namespace that the configuration no longer declares, and `ip netns exec` reports a
// namespace that it cannot find.
// resolveRef returns an error when it cannot read the configuration file. A file that
// holds a syntax error would otherwise appear as a missing namespace. When the operator
// has no read access, the error names the file and tells the operator to use sudo,
// because the configuration directory of a host is readable by root alone.
func resolveRef(ref string) (string, error) {
	cfg, err := loadConfig()
	if errors.Is(err, fs.ErrPermission) {
		return "", fmt.Errorf("cannot read %s to resolve the tailnet %q; run the command with sudo: %w", configPath(), ref, err)
	}
	if err != nil {
		return "", fmt.Errorf("failed to load config: %w", err)
	}
	if id, err := cfg.ResolveTailnetRef(ref); err == nil {
		return id, nil
	}
	return ref, nil
}

// --- Namespace execution helpers ---

// runInNamespace runs an arbitrary command inside the network namespace that
// belongs to tailnetID.  When passthrough is true the child process inherits
// stdin/stdout/stderr from the current process.
func runInNamespace(tailnetID string, args []string, passthrough bool) error {
	if !config.IsValidID(tailnetID) {
		return fmt.Errorf("invalid tailnet ID %q", tailnetID)
	}
	nsName := namespaces.GetNamespaceName(tailnetID)
	cmdArgs := append([]string{"netns", "exec", nsName}, args...)
	c := exec.Command("ip", cmdArgs...)
	if passthrough {
		c.Stdin = os.Stdin
		c.Stdout = os.Stdout
		c.Stderr = os.Stderr
	}
	if err := c.Run(); err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			os.Exit(exitErr.ExitCode())
		}
		return err
	}
	return nil
}

// runTailscaleInNamespace runs a tailscale sub-command inside the network
// namespace for tailnetID, pointing it at the correct per-tailnet socket.
func runTailscaleInNamespace(tailnetID string, tsArgs []string) error {
	socketPath := daemon.SocketPath(tailnetID)
	args := append([]string{"tailscale", "--socket=" + socketPath}, tsArgs...)
	return runInNamespace(tailnetID, args, true)
}

// --- Passthrough commands ---

func execCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "exec <tailnet-id> -- <command...>",
		Short: "Run a command inside a tailnet's network namespace",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) < 1 {
				return fmt.Errorf("exec requires a tailnet-id")
			}
			tailnetID, err := resolveRef(args[0])
			if err != nil {
				return err
			}
			dashIdx := cmd.ArgsLenAtDash()
			if dashIdx < 0 {
				return fmt.Errorf("exec requires a -- separator before the command")
			}
			cmdArgs := args[dashIdx:]
			if len(cmdArgs) == 0 {
				return fmt.Errorf("exec requires a command after --")
			}
			// The command reads the resolv.conf of tailscaled, so it resolves the name
			// of a peer. See issue #482.
			self, err := os.Executable()
			if err != nil {
				return fmt.Errorf("cannot locate hydrascale binary: %w", err)
			}
			return runInNamespace(tailnetID, nsExecArgs(self, daemon.ResolvConfPath(tailnetID), cmdArgs), true)
		},
	}
}

func pingCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ping <tailnet-id> <target>",
		Short: "Ping a Tailscale peer from within a tailnet's namespace",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			tailnetID, err := resolveRef(args[0])
			if err != nil {
				return err
			}
			return runTailscaleInNamespace(tailnetID, append([]string{"ping"}, args[1:]...))
		},
	}
}

func sshCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ssh <tailnet-id> <target>",
		Short: "SSH to a Tailscale peer via a tailnet's namespace",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			tailnetID, err := resolveRef(args[0])
			if err != nil {
				return err
			}
			return runTailscaleInNamespace(tailnetID, append([]string{"ssh"}, args[1:]...))
		},
	}
}

func tailscaleCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "tailscale <tailnet-id> -- <args...>",
		Short: "Run an arbitrary tailscale command inside a tailnet's namespace",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) < 1 {
				return fmt.Errorf("tailscale requires a tailnet-id")
			}
			tailnetID, err := resolveRef(args[0])
			if err != nil {
				return err
			}
			dashIdx := cmd.ArgsLenAtDash()
			if dashIdx < 0 {
				return fmt.Errorf("tailscale requires a -- separator before the arguments")
			}
			tsArgs := args[dashIdx:]
			return runTailscaleInNamespace(tailnetID, tsArgs)
		},
	}
}

func tuiCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "tui",
		Short: "Open the monitoring TUI (requires running daemon)",
		RunE: func(cmd *cobra.Command, args []string) error {
			return tui.Run(api.DefaultSocketPath)
		},
	}
}

func wrapCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "wrap <service-name> <tailnet-id>",
		Short: "Generate a systemd drop-in to run a service inside a tailnet namespace",
		Long: `Generate a systemd drop-in override that runs an existing service inside
a Hydrascale network namespace. The service will have access to the tailnet's
network and DNS.

Example:
  hydrascale wrap nginx personal
  hydrascale wrap my-app work --apply

This creates /etc/systemd/system/<service>.service.d/hydrascale.conf`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			serviceName := args[0]
			tailnetID, err := resolveRef(args[1])
			if err != nil {
				return err
			}
			apply, _ := cmd.Flags().GetBool("apply")

			validServiceName := regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._@-]{0,255}$`)
			if !validServiceName.MatchString(serviceName) {
				return fmt.Errorf("invalid service name %q (must be alphanumeric with ._@- only)", serviceName)
			}

			nsName := namespaces.GetNamespaceName(tailnetID)
			socketPath := daemon.SocketPath(tailnetID)

			dropin := fmt.Sprintf(`[Unit]
After=hydrascale.service
Requires=hydrascale.service

[Service]
# Run this service inside the Hydrascale namespace for tailnet %q
ExecStart=
ExecStart=/usr/bin/ip netns exec %s ${ORIG_EXEC_START}
Environment=TAILSCALE_SOCKET=%s
Environment=HYDRASCALE_TAILNET=%s
Environment=HYDRASCALE_NAMESPACE=%s
`, tailnetID, nsName, socketPath, tailnetID, nsName)

			if !apply {
				fmt.Printf("# Drop-in for %s.service → tailnet %s (namespace %s)\n", serviceName, tailnetID, nsName)
				fmt.Printf("# Save to: /etc/systemd/system/%s.service.d/hydrascale.conf\n", serviceName)
				fmt.Printf("# Or re-run with --apply to install automatically.\n")
				fmt.Printf("#\n")
				fmt.Printf("# NOTE: After installing, update ExecStart= in the drop-in to match\n")
				fmt.Printf("# your service's actual ExecStart command prefixed with:\n")
				fmt.Printf("#   /usr/bin/ip netns exec %s <original-command>\n\n", nsName)
				fmt.Print(dropin)
				return nil
			}

			dropinDir := fmt.Sprintf("/etc/systemd/system/%s.service.d", serviceName)
			dropinPath := fmt.Sprintf("%s/hydrascale.conf", dropinDir)

			if err := os.MkdirAll(dropinDir, 0755); err != nil {
				return fmt.Errorf("failed to create drop-in directory: %w", err)
			}
			if err := os.WriteFile(dropinPath, []byte(dropin), 0644); err != nil {
				return fmt.Errorf("failed to write drop-in: %w", err)
			}

			fmt.Printf("Installed drop-in: %s\n", dropinPath)
			fmt.Println("NOTE: Edit the ExecStart= line to match your service's command.")
			fmt.Println("Then run: sudo systemctl daemon-reload && sudo systemctl restart", serviceName)
			return nil
		},
	}
	cmd.Flags().Bool("apply", false, "Install the drop-in file directly (requires root)")
	return cmd
}

func envCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "env <tailnet-id>",
		Short: "Print shell environment for running commands in a tailnet namespace",
		Long: `Print the shell lines for a tailnet namespace.
An environment variable does not move the shell into the namespace. A command reaches the
tailnet through hydrascale exec.

hydrascale exec runs ip netns exec, which needs root. The function hstn calls sudo, so an
account that holds no root permission runs it.

The output holds three exports and a shell function named hstn. The function hstn runs one
command in the namespace of the tailnet:

  eval "$(hydrascale env personal)"
  hstn curl http://my-tailscale-host:8080

The direct form needs no function:
  sudo hydrascale exec personal -- curl http://my-tailscale-host:8080`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			tailnetID, err := resolveRef(args[0])
			if err != nil {
				return err
			}
			nsName := namespaces.GetNamespaceName(tailnetID)
			socketPath := daemon.SocketPath(tailnetID)

			// A script reads the three exports, so the command keeps them. No export
			// moves the shell into the namespace, so the command also prints the
			// function hstn. See FR-skills-5 through FR-skills-7.
			//
			// The function calls sudo, because ip netns exec needs root. sudo runs a
			// binary and never sees a shell function. sudo hstn therefore adds no
			// root permission. Issue #263 measured the failure.
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "export HYDRASCALE_TAILNET=%s\n", tailnetID)
			fmt.Fprintf(out, "export HYDRASCALE_NAMESPACE=%s\n", nsName)
			fmt.Fprintf(out, "export TAILSCALE_SOCKET=%s\n", socketPath)
			fmt.Fprintf(out, "# An environment variable does not move the shell into the namespace.\n")
			fmt.Fprintf(out, "# hydrascale exec runs ip netns exec, which needs root.\n")
			fmt.Fprintf(out, "# The function hstn calls sudo, so an account that holds no root permission runs it.\n")
			fmt.Fprintf(out, "# The function hstn runs one command in the namespace:\n")
			fmt.Fprintf(out, "#   hstn curl http://my-tailscale-host:8080\n")
			fmt.Fprintf(out, "hstn() { sudo hydrascale exec %s -- \"$@\"; }\n", tailnetID)
			return nil
		},
	}
}

func installCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install Hydrascale as a systemd service",
		Long: `Set up Hydrascale for running as a system service:
  - Creates required directories (/etc/hydrascale, /var/lib/hydrascale, /var/log/hydrascale)
  - Copies the binary to /usr/local/bin/ (if not already there)
  - Installs the systemd unit file
  - Copies example config if none exists

Run with --dry-run to see what would be done without making changes.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			dryRun, _ := cmd.Flags().GetBool("dry-run")

			steps := []struct {
				desc string
				fn   func() error
			}{
				{
					desc: "Create /etc/hydrascale",
					fn:   func() error { return os.MkdirAll("/etc/hydrascale", 0755) },
				},
				{
					desc: "Create /var/lib/hydrascale/state",
					fn:   func() error { return os.MkdirAll("/var/lib/hydrascale/state", 0750) },
				},
				{
					desc: "Create /var/log/hydrascale",
					fn:   func() error { return os.MkdirAll("/var/log/hydrascale", 0750) },
				},
				{
					desc: "Install binary to /usr/local/bin/hydrascale",
					fn: func() error {
						self, err := os.Executable()
						if err != nil {
							return fmt.Errorf("cannot find own binary: %w", err)
						}
						if self == "/usr/local/bin/hydrascale" {
							fmt.Println("  (already in place)")
							return nil
						}
						data, err := os.ReadFile(self)
						if err != nil {
							return err
						}
						return os.WriteFile("/usr/local/bin/hydrascale", data, 0755)
					},
				},
				{
					desc: "Install systemd unit",
					fn: func() error {
						return os.WriteFile("/etc/systemd/system/hydrascale.service", []byte(systemdUnit), 0644)
					},
				},
				{
					desc: "Copy example config to /etc/hydrascale/config.yaml (if absent)",
					fn: func() error {
						dst := "/etc/hydrascale/config.yaml"
						if _, err := os.Stat(dst); err == nil {
							fmt.Println("  (config already exists, skipping)")
							return nil
						}
						// Write a minimal starter config
						starter := `# Hydrascale configuration
# See: hydrascale --help and contrib/example-config.yaml for full options.
version: 2

tailnets: []

resolver:
  mode: unified
  bind_address: "127.0.0.53:5354"

reconciler:
  interval: 10s
`
						return os.WriteFile(dst, []byte(starter), 0640)
					},
				},
			}

			for _, step := range steps {
				if dryRun {
					fmt.Printf("[dry-run] %s\n", step.desc)
				} else {
					fmt.Printf("%s... ", step.desc)
					if err := step.fn(); err != nil {
						fmt.Printf("FAILED: %v\n", err)
						return err
					}
					fmt.Println("OK")
				}
			}

			if !dryRun {
				fmt.Println()
				fmt.Println("Installation complete. Next steps:")
				fmt.Println("  1. Edit /etc/hydrascale/config.yaml with your tailnets")
				fmt.Println("  2. sudo systemctl daemon-reload")
				fmt.Println("  3. sudo systemctl enable --now hydrascale")
				fmt.Println("  4. sudo hydrascale tui  (to monitor)")
			}

			return nil
		},
	}
	cmd.Flags().Bool("dry-run", false, "Show what would be done without making changes")
	return cmd
}

// healthWord returns the word that the status table shows for a tailscaled that answers.
// A state from an older daemon holds no Health field, and it reads healthy.
func healthWord(s *reconciler.TailnetState) string {
	if s.Health == "" {
		return "healthy"
	}
	return s.Health
}
