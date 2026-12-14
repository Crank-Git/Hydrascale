package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeBackendConfig writes a configuration file with the given extra lines and returns
// the path.
func writeBackendConfig(t *testing.T, extra string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	content := "version: 2\n" + extra + "tailnets:\n  - id: havoc\n"
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("write the configuration file: %v", err)
	}
	return path
}

func TestTheFirewallBackendDefaultsToIptables(t *testing.T) {
	cfg, err := LoadConfig(writeBackendConfig(t, ""))
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if got := cfg.EffectiveFirewallBackend(); got != BackendIptables {
		t.Errorf("EffectiveFirewallBackend = %q, want %q", got, BackendIptables)
	}
	if got := DefaultConfig().EffectiveFirewallBackend(); got != BackendIptables {
		t.Errorf("default configuration backend = %q, want %q", got, BackendIptables)
	}
}

func TestTheLoaderAcceptsBothFirewallBackends(t *testing.T) {
	for _, v := range []string{"iptables", "nftables"} {
		cfg, err := LoadConfig(writeBackendConfig(t, "firewall_backend: "+v+"\n"))
		if err != nil {
			t.Fatalf("LoadConfig with %s: %v", v, err)
		}
		if got := cfg.EffectiveFirewallBackend(); got != v {
			t.Errorf("EffectiveFirewallBackend = %q, want %q", got, v)
		}
	}
}

func TestTheLoaderRejectsAnotherFirewallBackend(t *testing.T) {
	for _, v := range []string{"pf", "NFTABLES", "nft"} {
		_, err := LoadConfig(writeBackendConfig(t, "firewall_backend: "+v+"\n"))
		if err == nil {
			t.Errorf("LoadConfig accepts firewall_backend %s", v)
			continue
		}
		for _, want := range []string{"firewall_backend", "iptables", "nftables"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the error for %s lacks %q: %v", v, want, err)
			}
		}
	}
}
