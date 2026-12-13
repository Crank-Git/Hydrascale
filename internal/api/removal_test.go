package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hydrascale/internal/config"
	"hydrascale/internal/daemon"
	"hydrascale/internal/namespaces"
	"hydrascale/internal/reconciler"
	"hydrascale/internal/secrets"
)

// The test file declares the response shape rather than reading it from the package, so
// that a change to a Go type never hides a change to the wire format that the console
// reads.

type wireRemovalPlan struct {
	ID        string   `json:"id"`
	Namespace string   `json:"namespace"`
	HostVeth  string   `json:"host_veth"`
	StateDir  string   `json:"state_dir"`
	Commands  []string `json:"commands"`
	RuleCount int      `json:"rule_count"`
}

type wireDetail struct {
	TailscaleIPs []string `json:"tailscale_ips"`
	MagicDNSName string   `json:"magic_dns_name"`
	PeerCount    int      `json:"peer_count"`
	BackendState string   `json:"backend_state"`
	LoginURL     string   `json:"login_url"`
}

// reconcilerWithDaemon returns a reconciler over cfgPath and the mock daemon that it
// holds, so that a test states the tailscale status that the routes read.
func reconcilerWithDaemon(cfgPath string) (*reconciler.Reconciler, *mockDaemon) {
	dm := newMockDaemon()
	return reconciler.New(cfgPath, newMockNS(), dm, &mockRouting{}, 1*time.Second, nil, "10.200.0.0/16"), dm
}

func TestTheRemovalPlanRouteNamesEveryCommandThatTheRemovalRuns(t *testing.T) {
	// FR-console-29. The console dialog names every command, therefore the daemon states
	// them. The console repeats no rule of the daemon.
	cfgPath := writeTestConfig(t, "alpha")
	_, client, cleanup := startTestServer(t, newTestReconciler(cfgPath))
	defer cleanup()

	status, payload := callAccess(t, client, http.MethodGet, "/api/tailnet/alpha/removal-plan", "")
	if status != http.StatusOK {
		t.Fatalf("GET /api/tailnet/alpha/removal-plan returns %d and the body %s, want %d", status, payload, http.StatusOK)
	}

	var plan wireRemovalPlan
	if err := json.Unmarshal(payload, &plan); err != nil {
		t.Fatalf("parse the plan %s: %v", payload, err)
	}

	nsName := namespaces.GetNamespaceName("alpha")
	hostVeth, _ := namespaces.VethNames(nsName)

	if plan.ID != "alpha" {
		t.Errorf("the plan names the tailnet %q, want alpha", plan.ID)
	}
	if plan.Namespace != nsName {
		t.Errorf("the plan names the namespace %q, want %q", plan.Namespace, nsName)
	}
	if plan.HostVeth != hostVeth {
		t.Errorf("the plan names the veth device %q, want %q", plan.HostVeth, hostVeth)
	}
	if !strings.HasSuffix(plan.StateDir, "/alpha") {
		t.Errorf("the plan names the state directory %q, and it holds no tailnet identifier", plan.StateDir)
	}
	if plan.RuleCount < 1 {
		t.Errorf("the plan states %d iptables rules, want 1 or more", plan.RuleCount)
	}

	joined := strings.Join(plan.Commands, "\n")
	for _, want := range []string{nsName, hostVeth, plan.StateDir, "iptables"} {
		if !strings.Contains(joined, want) {
			t.Errorf("the commands of the plan name no %s:\n%s", want, joined)
		}
	}
}

func TestTheRemovalPlanRouteRefusesAnUnknownTailnet(t *testing.T) {
	cfgPath := writeTestConfig(t, "alpha")
	_, client, cleanup := startTestServer(t, newTestReconciler(cfgPath))
	defer cleanup()

	status, payload := callAccess(t, client, http.MethodGet, "/api/tailnet/beta/removal-plan", "")
	if status != http.StatusNotFound {
		t.Errorf("GET /api/tailnet/beta/removal-plan returns %d and the body %s, want %d", status, payload, http.StatusNotFound)
	}
}

func TestTheDetailRouteStatesTheBackendStateAndTheLoginURL(t *testing.T) {
	// The namespace view shows a warning dot for a tailnet that is not authenticated, and
	// the panel shows the login URL. The daemon reads both from tailscale status --json,
	// therefore the console invents neither.
	const loginURL = "https://controlplane.example.net/register/nodekey:0000"

	cfgPath := writeTestConfig(t, "alpha")
	r, dm := reconcilerWithDaemon(cfgPath)
	dm.statusResult = &daemon.TailscaleStatus{
		BackendState: "NeedsLogin",
		AuthURL:      loginURL,
	}

	_, client, cleanup := startTestServer(t, r)
	defer cleanup()

	status, payload := callAccess(t, client, http.MethodGet, "/api/tailnet/alpha/detail", "")
	if status != http.StatusOK {
		t.Fatalf("GET /api/tailnet/alpha/detail returns %d and the body %s, want %d", status, payload, http.StatusOK)
	}

	var detail wireDetail
	if err := json.Unmarshal(payload, &detail); err != nil {
		t.Fatalf("parse the detail %s: %v", payload, err)
	}
	if detail.BackendState != "NeedsLogin" {
		t.Errorf("the detail states the backend state %q, want NeedsLogin", detail.BackendState)
	}
	if detail.LoginURL != loginURL {
		t.Errorf("the detail states the login URL %q, want %q", detail.LoginURL, loginURL)
	}
}

func TestNoTailnetAddResponseBodyHoldsAnAuthKey(t *testing.T) {
	// FR-console-33. The add flow sends the auth key once, and no route returns it. SA-1
	// was an auth key in the body of GET /api/status.
	const authKey = "tskey-auth-kNotARealKey-000000000000"

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	secretsPath := filepath.Join(dir, "secrets.yaml")
	cfg := config.DefaultConfig()
	cfg.SecretsFile = secretsPath
	if err := config.SaveConfig(cfgPath, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	rec := newTestReconciler(cfgPath)
	_, client, cleanup := startTestServer(t, rec)
	defer cleanup()

	addBody := `{"id":"alpha","auth_key":"` + authKey + `"}`
	calls := []struct {
		method string
		target string
		body   string
	}{
		{http.MethodPost, "/api/tailnet/add", addBody},
		{http.MethodGet, "/api/status", ""},
		{http.MethodGet, "/api/config", ""},
		{http.MethodGet, "/api/tailnet/alpha/detail", ""},
		{http.MethodGet, "/api/tailnet/alpha/removal-plan", ""},
	}
	for _, call := range calls {
		_, payload := callAccess(t, client, call.method, call.target, call.body)
		if strings.Contains(string(payload), authKey) {
			t.Errorf("%s %s returns the auth key in the body %s", call.method, call.target, payload)
		}
	}

	// The add must really have stored the key, so that the assertions above test the
	// responses rather than an empty field.
	loaded, err := config.LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if len(loaded.Tailnets) != 1 {
		t.Fatalf("the configuration file holds %d tailnets after the add, want 1", len(loaded.Tailnets))
	}
	if loaded.Tailnets[0].AuthKey != "" {
		t.Errorf("the configuration file holds an auth key after the add")
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), authKey) {
		t.Errorf("the configuration file text holds the auth key")
	}
	info, err := os.Stat(secretsPath)
	if err != nil {
		t.Fatalf("the add wrote no secrets file: %v", err)
	}
	if info.Mode().Perm() != 0600 {
		t.Errorf("the secrets file has mode %04o, want 0600", info.Mode().Perm())
	}
	store, err := secrets.Load(secretsPath)
	if err != nil {
		t.Fatal(err)
	}
	if store.Tailnets["alpha"].AuthKey != authKey {
		t.Errorf("the secrets file does not hold the auth key of alpha")
	}
	for _, ev := range rec.Events() {
		if strings.Contains(ev.Message, authKey) || strings.Contains(ev.TailnetID, authKey) {
			t.Errorf("the event %s holds the auth key", ev.Type)
		}
	}
}

func TestTailnetAddKeepsTheConfigurationUnchangedWhenTheSecretsWriteFails(t *testing.T) {
	const authKey = "tskey-auth-kNotARealKey-111111111111"

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	secretsPath := filepath.Join(dir, "secrets.yaml")
	// A directory at the secrets path makes the write fail.
	if err := os.Mkdir(secretsPath, 0700); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.SecretsFile = secretsPath
	if err := config.SaveConfig(cfgPath, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	_, client, cleanup := startTestServer(t, newTestReconciler(cfgPath))
	defer cleanup()

	status, payload := callAccess(t, client, http.MethodPost, "/api/tailnet/add", `{"id":"alpha","auth_key":"`+authKey+`"}`)
	var resp struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal(payload, &resp); err != nil {
		t.Fatalf("parse the response %s (status %d): %v", payload, status, err)
	}
	if resp.OK {
		t.Errorf("the add reports ok when the secrets write fails: %s", payload)
	}
	if strings.Contains(string(payload), authKey) {
		t.Errorf("the error response holds the auth key: %s", payload)
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Errorf("the configuration file changed after a failed secrets write")
	}
}

func TestTailnetAddRemovesTheStoredKeyWhenTheConfigurationSaveFails(t *testing.T) {
	const authKey = "tskey-auth-kNotARealKey-222222222222"
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only directory")
	}

	cfgDir := filepath.Join(t.TempDir(), "etc")
	if err := os.Mkdir(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(cfgDir, "config.yaml")
	secretsPath := filepath.Join(t.TempDir(), "secrets.yaml")
	cfg := config.DefaultConfig()
	cfg.SecretsFile = secretsPath
	if err := config.SaveConfig(cfgPath, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	// SaveConfig writes a temporary file in the directory, so a read-only directory
	// makes the save fail after the route has stored the key.
	if err := os.Chmod(cfgDir, 0555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(cfgDir, 0755) })

	_, client, cleanup := startTestServer(t, newTestReconciler(cfgPath))
	defer cleanup()

	_, payload := callAccess(t, client, http.MethodPost, "/api/tailnet/add", `{"id":"alpha","auth_key":"`+authKey+`"}`)
	var resp struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(payload, &resp); err != nil {
		t.Fatalf("parse the response %s: %v", payload, err)
	}
	if resp.OK || !strings.Contains(resp.Message, "failed to save config") {
		t.Errorf("the response is %s, want ok false and the save error", payload)
	}
	if strings.Contains(string(payload), authKey) {
		t.Errorf("the error response holds the auth key")
	}

	store, err := secrets.Load(secretsPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, found := store.Tailnets["alpha"]; found {
		t.Errorf("the secrets file keeps an orphan entry for alpha")
	}
	raw, err := os.ReadFile(secretsPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), authKey) {
		t.Errorf("the secrets file still holds the auth key")
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Errorf("the configuration file changed")
	}
}

// removalFixture returns a configuration of the tailnets alpha and beta, and a secrets
// file that holds an entry for each. The first return value is the configuration path.
func removalFixture(t *testing.T, alphaKey, betaKey string) (cfgPath, secretsPath string) {
	t.Helper()
	cfgPath = writeTestConfig(t, "alpha", "beta")
	cfg, err := config.LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	secretsPath = cfg.SecretsFile
	store := &secrets.Store{Tailnets: map[string]secrets.Tailnet{
		"alpha": {AuthKey: alphaKey, HeadscaleAPIKey: alphaKey},
		"beta":  {AuthKey: betaKey},
	}}
	if err := secrets.Save(secretsPath, store); err != nil {
		t.Fatal(err)
	}
	return cfgPath, secretsPath
}

func TestTailnetRemoveDeletesOnlyTheSecretsEntryOfTheRemovedTailnet(t *testing.T) {
	const alphaKey = "tskey-auth-kAlphaNotReal-111111"
	const betaKey = "tskey-auth-kBetaNotReal-222222"
	cfgPath, secretsPath := removalFixture(t, alphaKey, betaKey)
	rec := newTestReconciler(cfgPath)
	_, client, cleanup := startTestServer(t, rec)
	defer cleanup()

	status, payload := callAccess(t, client, http.MethodPost, "/api/tailnet/remove", `{"id":"alpha"}`)
	if status != http.StatusOK {
		t.Fatalf("remove returns %d and the body %s", status, payload)
	}

	store, err := secrets.Load(secretsPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(store.Tailnets) != 1 || store.Tailnets["beta"].AuthKey != betaKey {
		t.Errorf("the secrets file holds %d entries, want only beta", len(store.Tailnets))
	}
	info, err := os.Stat(secretsPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Errorf("the mode is %04o, want 0600", info.Mode().Perm())
	}
	var found bool
	for _, ev := range rec.Events() {
		if ev.Type == EventSecretsEntryRemoved && ev.TailnetID == "alpha" {
			found = true
		}
		if strings.Contains(ev.Message, alphaKey) || strings.Contains(ev.Message, betaKey) {
			t.Errorf("the event %s holds a secret value", ev.Type)
		}
	}
	if !found {
		t.Error("the daemon records no secrets.entry_removed event for alpha")
	}
	if strings.Contains(string(payload), alphaKey) || strings.Contains(string(payload), betaKey) {
		t.Errorf("the response holds a secret value: %s", payload)
	}
}

func TestTailnetRemoveAcceptsATailnetThatHasNoSecretsEntry(t *testing.T) {
	cfgPath := writeTestConfig(t, "alpha")
	rec := newTestReconciler(cfgPath)
	_, client, cleanup := startTestServer(t, rec)
	defer cleanup()

	_, payload := callAccess(t, client, http.MethodPost, "/api/tailnet/remove", `{"id":"alpha"}`)
	var resp struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal(payload, &resp); err != nil || !resp.OK {
		t.Errorf("the response is %s, want ok true (%v)", payload, err)
	}
	for _, ev := range rec.Events() {
		if strings.HasPrefix(ev.Type, "secrets.") {
			t.Errorf("the daemon records %s for an absent entry", ev.Type)
		}
	}
}

func TestTailnetRemoveRecordsAnErrorEventAndStillRemovesTheNamespaceWhenTheSecretsWriteFails(t *testing.T) {
	cfgPath := writeTestConfig(t, "alpha")
	cfg, err := config.LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	// A directory at the secrets path makes the delete fail.
	if err := os.Mkdir(cfg.SecretsFile, 0700); err != nil {
		t.Fatal(err)
	}
	ns := newMockNS()
	ns.namespaces[ns.GetName("alpha")] = true
	rec := reconciler.New(cfgPath, ns, newMockDaemon(), &mockRouting{}, 1*time.Second, nil, "10.200.0.0/16")
	_, client, cleanup := startTestServer(t, rec)
	defer cleanup()

	_, payload := callAccess(t, client, http.MethodPost, "/api/tailnet/remove", `{"id":"alpha"}`)

	var failed bool
	for _, ev := range rec.Events() {
		if ev.Type == EventSecretsEntryRemoveFailed && ev.TailnetID == "alpha" {
			failed = true
		}
	}
	if !failed {
		t.Errorf("the daemon records no %s event", EventSecretsEntryRemoveFailed)
	}
	if left, _ := ns.List(); len(left) != 0 {
		t.Errorf("the namespace removal did not run: %v", left)
	}
	if !strings.Contains(string(payload), "secrets") {
		t.Errorf("the response does not report the failure: %s", payload)
	}
}
