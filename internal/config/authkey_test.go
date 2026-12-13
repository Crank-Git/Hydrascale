package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hydrascale/internal/secrets"
)

// writeSecretsKey writes a secrets file that holds one auth key, and returns its path.
func writeSecretsKey(t *testing.T, id, key string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "secrets.yaml")
	store := &secrets.Store{Tailnets: map[string]secrets.Tailnet{id: {AuthKey: key}}}
	if err := secrets.Save(path, store); err != nil {
		t.Fatalf("Save: %v", err)
	}
	return path
}

func TestResolveAuthKeyPrefersTheEnvironmentOverTheSecretsFile(t *testing.T) {
	t.Setenv("HYDRASCALE_AUTHKEY_MY_TAILNET", "env-key-123")
	path := writeSecretsKey(t, "my-tailnet", "secrets-key-456")
	got, err := ResolveAuthKey("my-tailnet", path, "config-key-789")
	if err != nil {
		t.Fatalf("ResolveAuthKey: %v", err)
	}
	if got != "env-key-123" {
		t.Errorf("ResolveAuthKey = %q, want the environment key", got)
	}
}

func TestResolveAuthKeyReadsTheSecretsFileBeforeTheConfigurationKey(t *testing.T) {
	os.Unsetenv("HYDRASCALE_AUTHKEY_MY_TAILNET")
	path := writeSecretsKey(t, "my-tailnet", "secrets-key-456")
	got, err := ResolveAuthKey("my-tailnet", path, "config-key-789")
	if err != nil {
		t.Fatalf("ResolveAuthKey: %v", err)
	}
	if got != "secrets-key-456" {
		t.Errorf("ResolveAuthKey = %q, want the secrets key", got)
	}
}

func TestResolveAuthKeyFallsBackToTheConfigurationKeyBeforeMigration(t *testing.T) {
	os.Unsetenv("HYDRASCALE_AUTHKEY_MY_TAILNET")
	path := filepath.Join(t.TempDir(), "absent.yaml")
	got, err := ResolveAuthKey("my-tailnet", path, "config-key-789")
	if err != nil {
		t.Fatalf("ResolveAuthKey: %v", err)
	}
	if got != "config-key-789" {
		t.Errorf("ResolveAuthKey = %q, want the configuration key", got)
	}
}

func TestResolveAuthKeyReturnsEmptyWhenNoSourceHoldsAKey(t *testing.T) {
	os.Unsetenv("HYDRASCALE_AUTHKEY_MY_TAILNET")
	got, err := ResolveAuthKey("my-tailnet", filepath.Join(t.TempDir(), "absent.yaml"), "")
	if err != nil || got != "" {
		t.Errorf("ResolveAuthKey = %q, %v, want an empty key and no error", got, err)
	}
}

func TestResolveAuthKeyReturnsAnErrorForAnUnsafeSecretsFileWithoutTheKey(t *testing.T) {
	os.Unsetenv("HYDRASCALE_AUTHKEY_MY_TAILNET")
	path := writeSecretsKey(t, "my-tailnet", "secrets-key-456")
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	_, err := ResolveAuthKey("my-tailnet", path, "")
	if err == nil {
		t.Fatal("ResolveAuthKey returns no error for a secrets file of mode 0644")
	}
	if strings.Contains(err.Error(), "secrets-key-456") {
		t.Errorf("the error holds the key: %v", err)
	}
}

const twoKeyConfig = `
version: 2
secrets_file: %s
tailnets:
  - id: alpha
    auth_key: tskey-auth-ALPHA-0001
  - id: beta
    auth_key: tskey-auth-BETA-0002
`

func writeMigrationConfig(t *testing.T, secretsPath string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := strings.Replace(twoKeyConfig, "%s", secretsPath, 1)
	if err := os.WriteFile(path, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMigrateAuthKeysMovesEveryKeyToTheSecretsFile(t *testing.T) {
	secretsPath := filepath.Join(t.TempDir(), "secrets.yaml")
	cfgPath := writeMigrationConfig(t, secretsPath)

	ids, err := MigrateAuthKeys(cfgPath)
	if err != nil {
		t.Fatalf("MigrateAuthKeys: %v", err)
	}
	if len(ids) != 2 || ids[0] != "alpha" || ids[1] != "beta" {
		t.Errorf("MigrateAuthKeys returns %v, want [alpha beta]", ids)
	}

	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "auth_key") || strings.Contains(string(raw), "tskey-auth") {
		t.Errorf("the configuration file still holds an auth key:\n%s", raw)
	}
	info, err := os.Stat(secretsPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Errorf("the secrets file has mode %04o, want 0600", info.Mode().Perm())
	}
	store, err := secrets.Load(secretsPath)
	if err != nil {
		t.Fatal(err)
	}
	if store.Tailnets["alpha"].AuthKey != "tskey-auth-ALPHA-0001" || store.Tailnets["beta"].AuthKey != "tskey-auth-BETA-0002" {
		t.Errorf("the secrets file lacks a migrated key")
	}
}

func TestMigrateAuthKeysChangesNothingWhenTheConfigurationHoldsNoKey(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("version: 2\ntailnets:\n  - id: alpha\n"), 0644); err != nil {
		t.Fatal(err)
	}
	ids, err := MigrateAuthKeys(cfgPath)
	if err != nil || len(ids) != 0 {
		t.Errorf("MigrateAuthKeys = %v, %v, want no tailnet and no error", ids, err)
	}
}

func TestMigrateAuthKeysKeepsTheConfigurationUnchangedWhenTheSecretsWriteFails(t *testing.T) {
	// A directory at the secrets path makes secrets.Save fail.
	secretsPath := filepath.Join(t.TempDir(), "secrets.yaml")
	if err := os.Mkdir(secretsPath, 0700); err != nil {
		t.Fatal(err)
	}
	cfgPath := writeMigrationConfig(t, secretsPath)
	before, _ := os.ReadFile(cfgPath)

	_, err := MigrateAuthKeys(cfgPath)
	if err == nil {
		t.Fatal("MigrateAuthKeys returns no error when the secrets write fails")
	}
	if strings.Contains(err.Error(), "tskey-auth") {
		t.Errorf("the error holds a key: %v", err)
	}
	after, _ := os.ReadFile(cfgPath)
	if string(before) != string(after) {
		t.Errorf("the configuration file changed after a failed migration")
	}
	// The loader still reads the key, so the daemon keeps working.
	cfg, err := LoadConfig(cfgPath)
	if err != nil || cfg.Tailnets[0].AuthKey != "tskey-auth-ALPHA-0001" {
		t.Errorf("the configuration no longer loads with its key: %v", err)
	}
}

func TestMigrateAuthKeysKeepsAKeyThatTheSecretsFileAlreadyHolds(t *testing.T) {
	secretsPath := writeSecretsKey(t, "alpha", "tskey-auth-EXISTING")
	cfgPath := writeMigrationConfig(t, secretsPath)
	if _, err := MigrateAuthKeys(cfgPath); err != nil {
		t.Fatal(err)
	}
	store, err := secrets.Load(secretsPath)
	if err != nil {
		t.Fatal(err)
	}
	if store.Tailnets["alpha"].AuthKey != "tskey-auth-EXISTING" {
		t.Errorf("the migration replaced a key of the secrets file")
	}
	if store.Tailnets["beta"].AuthKey != "tskey-auth-BETA-0002" {
		t.Errorf("the migration dropped the key of beta")
	}
}
