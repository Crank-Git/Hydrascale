package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hydrascale/internal/secrets"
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

func TestRemoveSecretsEntryDeletesTheEntryAndRecordsOneEventWithNoSecret(t *testing.T) {
	const key = "tskey-auth-kNotReal-444444"
	path := filepath.Join(t.TempDir(), "secrets.yaml")
	store := &secrets.Store{Tailnets: map[string]secrets.Tailnet{
		"alpha": {AuthKey: key}, "beta": {AuthKey: "other"},
	}}
	if err := secrets.Save(path, store); err != nil {
		t.Fatal(err)
	}
	var types, messages []string
	record := func(eventType, tailnetID, message string) {
		types = append(types, eventType+" "+tailnetID)
		messages = append(messages, message)
	}
	var out bytes.Buffer

	if err := removeSecretsEntry(path, "alpha", record, &out); err != nil {
		t.Fatalf("removeSecretsEntry: %v", err)
	}

	got, err := secrets.Load(path)
	if err != nil || len(got.Tailnets) != 1 || got.Tailnets["beta"].AuthKey != "other" {
		t.Errorf("the secrets file holds %v (%v), want only beta", got, err)
	}
	if len(types) != 1 || types[0] != "secrets.entry_removed alpha" {
		t.Errorf("the events are %q", types)
	}
	if strings.Contains(strings.Join(messages, "")+out.String(), key) {
		t.Error("an event or the output holds the auth key")
	}
}

func TestRemoveSecretsEntryReturnsAndRecordsAFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.yaml")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	var types []string
	record := func(eventType, tailnetID, message string) { types = append(types, eventType) }

	if err := removeSecretsEntry(path, "alpha", record, io.Discard); err == nil {
		t.Error("removeSecretsEntry returns no error for a directory at the secrets path")
	}
	if len(types) != 1 || types[0] != "secrets.entry_remove_failed" {
		t.Errorf("the events are %q", types)
	}
}
