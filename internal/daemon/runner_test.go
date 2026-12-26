package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"hydrascale/internal/execx"
	"hydrascale/internal/namespaces"
)

// startCall returns the one command that Start runs for the tailnet corp in the namespace
// ns-corp, with the state directory under base.
func startCall(t *testing.T, base string) execx.Call {
	t.Helper()

	stateDir := filepath.Join(base, "corp")
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	return execx.Call{Name: "ip", Args: []string{
		"netns", "exec", "ns-corp",
		self, "__nsdaemon",
		"--etc-upper", filepath.Join(stateDir, "etc-upper"),
		"--etc-work", filepath.Join(stateDir, "etc-work"),
		"--unprotected-file", filepath.Join(stateDir, "dns-unprotected"),
		"--",
		"tailscaled",
		"--state=" + filepath.Join(stateDir, "tailscaled.state"),
		"--socket=" + filepath.Join(stateDir, "tailscaled.sock"),
		"--statedir=" + stateDir,
		"--port=" + strconv.Itoa(namespaces.ListenPort(namespaces.VethIndex("ns-corp"))),
	}}
}

func TestStartRunsTheFullCommandListInOrder(t *testing.T) {
	base := t.TempDir()
	stateDir := filepath.Join(base, "corp")
	want := startCall(t, base)

	rec := execx.NewRecorder(t)
	rec.ScriptStart(execx.StartResult{Pid: 4321}, want.Name, want.Args...)

	m := &RealManager{Runner: rec, Starter: rec, StateDir: base}
	if err := m.Start("corp", "ns-corp", false); err != nil {
		t.Fatalf("Start: %v", err)
	}

	got := rec.Calls()
	if len(got) != 1 {
		t.Fatalf("Start ran %d commands, want 1", len(got))
	}
	if got[0].String() != want.String() {
		t.Errorf("command = %q, want %q", got[0].String(), want.String())
	}

	pid, err := os.ReadFile(filepath.Join(stateDir, "tailscaled.pid"))
	if err != nil {
		t.Fatalf("read the PID file: %v", err)
	}
	if strings.TrimSpace(string(pid)) != "4321" {
		t.Errorf("the PID file holds %q, want %q", pid, "4321")
	}
}

func TestStartKeepsTheProcessAttributesOfTheChild(t *testing.T) {
	base := t.TempDir()
	t.Setenv("HYDRASCALE_AUTHKEY_CORP", "tskey-auth-kTESTSECRET123")
	want := startCall(t, base)

	rec := execx.NewRecorder(t)
	rec.ScriptStart(execx.StartResult{Pid: 4321}, want.Name, want.Args...)

	m := &RealManager{Runner: rec, Starter: rec, StateDir: base}
	if err := m.Start("corp", "ns-corp", false); err != nil {
		t.Fatalf("Start: %v", err)
	}

	specs := rec.Specs()
	if len(specs) != 1 {
		t.Fatalf("Start started %d children, want 1", len(specs))
	}
	spec := specs[0]

	if spec.SysProcAttr == nil {
		t.Fatal("Start set no process attributes, and Pdeathsig stops an orphaned tailscaled")
	}
	if !spec.SysProcAttr.Setpgid {
		t.Error("Start set no Setpgid on the child")
	}
	if spec.SysProcAttr.Pdeathsig != syscall.SIGTERM {
		t.Errorf("Pdeathsig = %v, want SIGTERM", spec.SysProcAttr.Pdeathsig)
	}
	for _, entry := range spec.Env {
		if strings.HasPrefix(entry, "HYDRASCALE_") {
			t.Errorf("the child environment carries %q", entry)
		}
		if strings.Contains(entry, "tskey-auth-kTESTSECRET123") {
			t.Errorf("the child environment carries an auth key value: %q", entry)
		}
	}
}

// A tailscaled that restores its login from the state file needs no `tailscale up`. That
// command fails when the operator set another preference, for example --accept-routes.
func TestAuthorizeDaemonKeepsThePreferencesOfATailnetThatIsLoggedIn(t *testing.T) {
	base := t.TempDir()
	stateDir := filepath.Join(base, "corp")
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		t.Fatalf("create the state directory: %v", err)
	}
	socketPath := filepath.Join(stateDir, "tailscaled.sock")
	if err := os.WriteFile(socketPath, nil, 0600); err != nil {
		t.Fatalf("create the socket file: %v", err)
	}
	prefix := []string{"netns", "exec", "ns-corp", "tailscale", "--socket=" + socketPath}

	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte(`{"BackendState":"Running"}`)}, "ip", append(prefix, "status", "--json")...)
	rec.Script(execx.Result{}, "ip", append(prefix, "set", "--accept-dns=true")...)

	m := &RealManager{Runner: rec, Starter: rec, StateDir: base}
	if err := m.AuthorizeDaemon("corp", "ns-corp", "tskey-auth-kNotARealKey000000", ""); err != nil {
		t.Fatalf("AuthorizeDaemon: %v", err)
	}
	for _, c := range rec.Calls() {
		if slices.Contains(c.Args, "up") {
			t.Errorf("the daemon ran tailscale up for a tailnet that is logged in: %v", c.Args)
		}
	}
}

func TestAuthorizeDaemonKeepsTheAuthKeyOutOfTheArgumentList(t *testing.T) {
	const authKey = "tskey-auth-kTESTSECRET123"

	base := t.TempDir()
	stateDir := filepath.Join(base, "corp")
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		t.Fatalf("create the state directory: %v", err)
	}
	socketPath := filepath.Join(stateDir, "tailscaled.sock")
	if err := os.WriteFile(socketPath, nil, 0600); err != nil {
		t.Fatalf("create the socket file: %v", err)
	}
	authKeyPath := filepath.Join(stateDir, "authkey")

	want := execx.Call{Name: "ip", Args: []string{
		"netns", "exec", "ns-corp",
		"tailscale", "--socket=" + socketPath, "up", "--accept-dns=true",
		"--auth-key=file:" + authKeyPath,
	}}

	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte(`{"BackendState":"NeedsLogin"}`)}, "ip",
		"netns", "exec", "ns-corp", "tailscale", "--socket="+socketPath, "status", "--json")
	rec.Script(execx.Result{}, want.Name, want.Args...)

	m := &RealManager{Runner: rec, Starter: rec, StateDir: base}
	if err := m.AuthorizeDaemon("corp", "ns-corp", authKey, ""); err != nil {
		t.Fatalf("AuthorizeDaemon: %v", err)
	}

	got := rec.Calls()
	if len(got) != 2 {
		t.Fatalf("AuthorizeDaemon ran %d commands, want 2:\n%v", len(got), got)
	}
	if got[1].String() != want.String() {
		t.Errorf("command = %q, want %q", got[1].String(), want.String())
	}
	for _, a := range got[1].Args {
		if strings.Contains(a, authKey) {
			t.Errorf("the argument list carries the auth key: %q", a)
		}
	}
	if _, err := os.Stat(authKeyPath); !os.IsNotExist(err) {
		t.Errorf("the auth key file stayed behind at %s", authKeyPath)
	}
}

func TestGetStatusRunsTheStatusCommandThroughTheRunner(t *testing.T) {
	base := t.TempDir()
	socketPath := filepath.Join(base, "corp", "tailscaled.sock")

	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte(`{"MagicDNSSuffix":"corp.ts.net"}`)},
		"ip", "netns", "exec", "ns-corp",
		"tailscale", "--socket="+socketPath, "status", "--json")

	m := &RealManager{Runner: rec, Starter: rec, StateDir: base}
	status, err := m.GetStatus(t.Context(), "ns-corp", "corp")
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	if status.MagicDNSSuffix != "corp.ts.net" {
		t.Errorf("MagicDNSSuffix = %q, want %q", status.MagicDNSSuffix, "corp.ts.net")
	}
	if len(rec.Calls()) != 1 {
		t.Errorf("GetStatus ran %d commands, want 1", len(rec.Calls()))
	}
}

func TestGetSplitDNSRoutesRunsTheDNSStatusCommandThroughTheRunner(t *testing.T) {
	base := t.TempDir()
	socketPath := filepath.Join(base, "corp", "tailscaled.sock")

	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte(`{"SplitDNSRoutes":{"zeta.example.com":[{"Addr":"100.100.100.100"}],"acme.example.com":[{"Addr":"100.100.100.100"}]}}`)},
		"ip", "netns", "exec", "ns-corp",
		"tailscale", "--socket="+socketPath, "dns", "status", "--json")

	m := &RealManager{Runner: rec, Starter: rec, StateDir: base}
	domains, err := m.GetSplitDNSRoutes(t.Context(), "ns-corp", "corp")
	if err != nil {
		t.Fatalf("GetSplitDNSRoutes: %v", err)
	}
	if len(domains) != 2 || domains[0] != "acme.example.com" || domains[1] != "zeta.example.com" {
		t.Errorf("domains = %v, want [acme.example.com zeta.example.com]", domains)
	}

	want := execx.Call{Name: "ip", Args: []string{"netns", "exec", "ns-corp",
		"tailscale", "--socket=" + socketPath, "dns", "status", "--json"}}
	got := rec.Calls()
	if len(got) != 1 {
		t.Fatalf("GetSplitDNSRoutes ran %d commands, want 1", len(got))
	}
	if got[0].String() != want.String() {
		t.Errorf("command = %q, want %q", got[0].String(), want.String())
	}
}

func TestGetSplitDNSRoutesReturnsEmptyForAMissingField(t *testing.T) {
	base := t.TempDir()
	socketPath := filepath.Join(base, "corp", "tailscaled.sock")

	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte(`{"MissingMagicDNS":null}`)},
		"ip", "netns", "exec", "ns-corp",
		"tailscale", "--socket="+socketPath, "dns", "status", "--json")

	m := &RealManager{Runner: rec, Starter: rec, StateDir: base}
	domains, err := m.GetSplitDNSRoutes(t.Context(), "ns-corp", "corp")
	if err != nil {
		t.Fatalf("GetSplitDNSRoutes: %v", err)
	}
	if len(domains) != 0 {
		t.Errorf("domains = %v, want empty", domains)
	}
}

func TestGetSplitDNSRoutesReturnsTheCommandFailure(t *testing.T) {
	base := t.TempDir()
	socketPath := filepath.Join(base, "corp", "tailscaled.sock")

	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Err: fmt.Errorf("exit status 1")},
		"ip", "netns", "exec", "ns-corp",
		"tailscale", "--socket="+socketPath, "dns", "status", "--json")

	m := &RealManager{Runner: rec, Starter: rec, StateDir: base}
	if _, err := m.GetSplitDNSRoutes(t.Context(), "ns-corp", "corp"); err == nil {
		t.Fatal("GetSplitDNSRoutes returned no error for a failed command")
	}
}

// refreshSocket creates the state directory and the socket file of the tailnet corp under
// base, and it returns the path of the socket.
func refreshSocket(t *testing.T, base string) string {
	t.Helper()

	stateDir := filepath.Join(base, "corp")
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		t.Fatalf("create the state directory: %v", err)
	}
	socketPath := filepath.Join(stateDir, "tailscaled.sock")
	if err := os.WriteFile(socketPath, nil, 0600); err != nil {
		t.Fatalf("create the socket file: %v", err)
	}
	return socketPath
}

func TestTheDNSRefreshWaitsForNoDeadlineWhenTheBackendStateIsNotRunning(t *testing.T) {
	base := t.TempDir()
	socketPath := refreshSocket(t, base)

	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte(`{"BackendState":"NeedsLogin"}`)},
		"ip", "netns", "exec", "ns-corp",
		"tailscale", "--socket="+socketPath, "status", "--json")

	m := &RealManager{Runner: rec, Starter: rec, StateDir: base}

	start := time.Now()
	done, err := m.RefreshDNSConfigIfReady("corp", "ns-corp")
	elapsed := time.Since(start)

	if err != nil {
		t.Fatalf("RefreshDNSConfigIfReady: %v", err)
	}
	if done {
		t.Error("the refresh reports a refresh, and the backend state is NeedsLogin")
	}
	if elapsed > time.Second {
		t.Errorf("the refresh took %v, and it must read the state one time", elapsed)
	}
	if len(rec.Calls()) != 1 {
		t.Errorf("the refresh ran %d commands, want 1:\n%v", len(rec.Calls()), rec.Calls())
	}
}

func TestTheDNSRefreshRunsNoCommandWhenTheSocketIsAbsent(t *testing.T) {
	base := t.TempDir()

	rec := execx.NewRecorder(t)
	m := &RealManager{Runner: rec, Starter: rec, StateDir: base}

	done, err := m.RefreshDNSConfigIfReady("corp", "ns-corp")
	if err != nil {
		t.Fatalf("RefreshDNSConfigIfReady: %v", err)
	}
	if done {
		t.Error("the refresh reports a refresh, and the socket is absent")
	}
	if len(rec.Calls()) != 0 {
		t.Errorf("the refresh ran %d commands, want 0:\n%v", len(rec.Calls()), rec.Calls())
	}
}

func TestTheDNSRefreshFlipsAcceptDNSWhenTheBackendStateIsRunning(t *testing.T) {
	base := t.TempDir()
	socketPath := refreshSocket(t, base)

	want := []execx.Call{
		{Name: "ip", Args: []string{"netns", "exec", "ns-corp",
			"tailscale", "--socket=" + socketPath, "status", "--json"}},
		{Name: "ip", Args: []string{"netns", "exec", "ns-corp",
			"tailscale", "--socket=" + socketPath, "set", "--accept-dns=false"}},
		{Name: "ip", Args: []string{"netns", "exec", "ns-corp",
			"tailscale", "--socket=" + socketPath, "set", "--accept-dns=true"}},
	}

	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte(`{"BackendState":"Running"}`)}, want[0].Name, want[0].Args...)
	rec.Script(execx.Result{}, want[1].Name, want[1].Args...)
	rec.Script(execx.Result{}, want[2].Name, want[2].Args...)

	m := &RealManager{Runner: rec, Starter: rec, StateDir: base}

	done, err := m.RefreshDNSConfigIfReady("corp", "ns-corp")
	if err != nil {
		t.Fatalf("RefreshDNSConfigIfReady: %v", err)
	}
	if !done {
		t.Error("the refresh reports no refresh, and the backend state is Running")
	}

	got := rec.Calls()
	if len(got) != len(want) {
		t.Fatalf("the refresh ran %d commands, want %d:\n%v", len(got), len(want), got)
	}
	for i := range want {
		if got[i].String() != want[i].String() {
			t.Errorf("command %d = %q, want %q", i, got[i].String(), want[i].String())
		}
	}
}

func TestARealManagerWithNoRunnerUsesTheOSRunner(t *testing.T) {
	m := &RealManager{}
	if _, ok := m.runner().(execx.OSRunner); !ok {
		t.Errorf("runner() = %T, want execx.OSRunner", m.runner())
	}
	if _, ok := m.starter().(execx.OSStarter); !ok {
		t.Errorf("starter() = %T, want execx.OSStarter", m.starter())
	}
	if m.stateDir() != DefaultStateDir {
		t.Errorf("stateDir() = %q, want %q", m.stateDir(), DefaultStateDir)
	}
}

func TestCheckHealthReturnsTheBackendStateOfEachValue(t *testing.T) {
	base := t.TempDir()
	args := []string{"netns", "exec", "ns-corp", "tailscale",
		"--socket=" + filepath.Join(base, "corp", "tailscaled.sock"), "status", "--json"}

	for _, state := range []string{"Running", "NeedsLogin", "NeedsMachineAuth", "NoState", "Starting", "Stopped"} {
		rec := execx.NewRecorder(t)
		rec.Script(execx.Result{Output: []byte(`{"Version":"1.80","BackendState":"` + state + `"}`)}, "ip", args...)
		m := &RealManager{Runner: rec, StateDir: base}

		got, err := m.CheckHealth("ns-corp", "corp")
		if err != nil || got != state {
			t.Errorf("CheckHealth = %q, %v; want %q", got, err, state)
		}
	}
}

func TestCheckHealthFailsWhenTheStatusQueryFails(t *testing.T) {
	base := t.TempDir()
	args := []string{"netns", "exec", "ns-corp", "tailscale",
		"--socket=" + filepath.Join(base, "corp", "tailscaled.sock"), "status", "--json"}
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Err: fmt.Errorf("connection refused")}, "ip", args...)
	m := &RealManager{Runner: rec, StateDir: base}

	if got, err := m.CheckHealth("ns-corp", "corp"); err == nil {
		t.Errorf("CheckHealth = %q, nil; want an error", got)
	}
}

func TestCheckHealthFailsWhenTheOutputIsNotJSON(t *testing.T) {
	base := t.TempDir()
	args := []string{"netns", "exec", "ns-corp", "tailscale",
		"--socket=" + filepath.Join(base, "corp", "tailscaled.sock"), "status", "--json"}
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte("not json")}, "ip", args...)
	m := &RealManager{Runner: rec, StateDir: base}

	if _, err := m.CheckHealth("ns-corp", "corp"); err == nil {
		t.Error("CheckHealth returned no error for output that is not JSON")
	}
}
