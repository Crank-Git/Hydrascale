package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type recordedEvent struct{ kind, tailnet, message string }

func writeKeyedConfig(t *testing.T, secretsPath string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := "version: 2\nsecrets_file: " + secretsPath + "\ntailnets:\n" +
		"  - id: alpha\n    auth_key: tskey-auth-ALPHA-0001\n" +
		"  - id: beta\n    auth_key: tskey-auth-BETA-0002\n"
	if err := os.WriteFile(path, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMigrationRecordsOneEventPerTailnetAndNoKeyReachesTheOutput(t *testing.T) {
	secretsPath := filepath.Join(t.TempDir(), "secrets.yaml")
	cfgPath := writeKeyedConfig(t, secretsPath)
	var events []recordedEvent
	var out bytes.Buffer

	err := migrateAuthKeys(cfgPath, func(kind, tailnet, message string) {
		events = append(events, recordedEvent{kind, tailnet, message})
	}, &out)
	if err != nil {
		t.Fatalf("migrateAuthKeys: %v", err)
	}
	if len(events) != 2 || events[0].tailnet != "alpha" || events[1].tailnet != "beta" {
		t.Fatalf("events = %v, want one event for alpha and one for beta", events)
	}
	all := out.String()
	for _, e := range events {
		all += e.kind + e.tailnet + e.message
	}
	if strings.Contains(all, "tskey-auth") {
		t.Errorf("an event or a log line holds an auth key: %s", all)
	}
	raw, _ := os.ReadFile(cfgPath)
	if strings.Contains(string(raw), "auth_key") {
		t.Errorf("the configuration file still holds auth_key")
	}
}

func TestMigrationReportsTheErrorAndKeepsTheConfigurationWhenTheSecretsWriteFails(t *testing.T) {
	secretsPath := filepath.Join(t.TempDir(), "secrets.yaml")
	if err := os.Mkdir(secretsPath, 0700); err != nil {
		t.Fatal(err)
	}
	cfgPath := writeKeyedConfig(t, secretsPath)
	before, _ := os.ReadFile(cfgPath)
	var events []recordedEvent
	var out bytes.Buffer

	err := migrateAuthKeys(cfgPath, func(kind, tailnet, message string) {
		events = append(events, recordedEvent{kind, tailnet, message})
	}, &out)
	if err == nil {
		t.Fatal("migrateAuthKeys returns no error when the secrets write fails")
	}
	after, _ := os.ReadFile(cfgPath)
	if string(before) != string(after) {
		t.Errorf("the configuration file changed")
	}
	all := err.Error() + out.String()
	for _, e := range events {
		all += e.kind + e.message
	}
	if len(events) != 1 {
		t.Errorf("events = %v, want one failure event", events)
	}
	if strings.Contains(all, "tskey-auth") {
		t.Errorf("an error, event, or log line holds an auth key: %s", all)
	}
}
