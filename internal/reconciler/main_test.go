package reconciler

import (
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"hydrascale/internal/config"
)

// defaultPathReads counts the calls that name the secrets path of the host.
var defaultPathReads atomic.Int32

// TestMain replaces the auth key resolver, so that no test opens
// /etc/hydrascale/secrets.yaml. The gate host runs a live daemon with a real file there.
// The replacement reads an absent file instead, and the run fails when a test asked for
// the default path.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "hs-reconciler-secrets-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	absent := filepath.Join(dir, "absent-secrets.yaml")
	AuthKeyResolver = func(id, secretsPath, configKey string) (string, error) {
		if secretsPath == config.DefaultSecretsPath {
			defaultPathReads.Add(1)
			secretsPath = absent
		}
		return config.ResolveAuthKey(id, secretsPath, configKey)
	}
	code := m.Run()
	os.RemoveAll(dir)
	if n := defaultPathReads.Load(); n > 0 && code == 0 {
		fmt.Fprintf(os.Stderr, "FAIL: %d resolve calls named the default secrets path; set secrets_file in the test configuration\n", n)
		code = 1
	}
	os.Exit(code)
}

func TestTheResolverOfTheTestsNeverOpensTheHostSecretsPath(t *testing.T) {
	// A call that names the default path reaches the replacement, which reads an absent
	// file. The assertion shows the host file stays closed.
	before := defaultPathReads.Load()
	got, err := AuthKeyResolver("alpha", config.DefaultSecretsPath, "")
	if err != nil || got != "" {
		t.Fatalf("AuthKeyResolver = %q, %v, want an empty key and no error", got, err)
	}
	if defaultPathReads.Load() != before+1 {
		t.Fatal("the replacement did not see the default path")
	}
	// The run must not fail for this deliberate call.
	defaultPathReads.Store(before)
}
