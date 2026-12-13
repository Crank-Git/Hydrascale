package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestAFailedServePrintsNoUsageText(t *testing.T) {
	useConfig(t, "firewall_backend: pf\n")
	configured := cfgFile
	var out bytes.Buffer
	root := rootCommand()
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"--config", configured, "serve"})

	err := root.Execute()

	if err == nil {
		t.Fatal("serve accepted an invalid firewall_backend value")
	}
	if got := exitCode(err); got != 78 {
		t.Errorf("exitCode = %d, want 78 (error %v)", got, err)
	}
	if strings.Contains(out.String(), "Usage:") {
		t.Errorf("serve printed usage text:\n%s", out.String())
	}
	// main prints the error, so cobra must print it zero times.
	if strings.Contains(out.String(), "Error:") {
		t.Errorf("cobra printed the error as well as main:\n%s", out.String())
	}
}
