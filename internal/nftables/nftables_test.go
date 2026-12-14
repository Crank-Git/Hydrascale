package nftables

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"hydrascale/internal/execx"
)

const realVersion = "nftables v1.0.9 (Old Doc Yak #3)\n"

func TestVersionReadsTheVersionOfNft(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte(realVersion)}, "nft", "--version")
	res, err := Version(context.Background(), rec)
	if err != nil {
		t.Fatalf("Version: %v", err)
	}
	if res.Found != "1.0.9" || res.Minimum != MinimumVersion || !res.Supported {
		t.Errorf("Version = %+v, want Found 1.0.9 and Supported", res)
	}
}

func TestVersionAcceptsTheMinimumAndNewerVersions(t *testing.T) {
	for _, v := range []string{MinimumVersion, "0.9.9", "0.10.0", "1.0.0", "2.1.3"} {
		rec := execx.NewRecorder(t)
		rec.Script(execx.Result{Output: []byte("nftables v" + v + " (x)\n")}, "nft", "--version")
		res, err := Version(context.Background(), rec)
		if err != nil || !res.Supported {
			t.Errorf("Version(%s) = %+v, %v; want Supported", v, res, err)
		}
	}
}

func TestVersionRejectsAnOlderVersion(t *testing.T) {
	for _, v := range []string{"0.9.3", "0.8.9", "0.7.0"} {
		rec := execx.NewRecorder(t)
		rec.Script(execx.Result{Output: []byte("nftables v" + v + " (x)\n")}, "nft", "--version")
		res, err := Version(context.Background(), rec)
		if err != nil {
			t.Errorf("Version(%s) returns the error %v", v, err)
			continue
		}
		if res.Supported || res.Found != v {
			t.Errorf("Version(%s) = %+v, want Found %s and not Supported", v, res, v)
		}
	}
}

func TestVersionFailsWhenNftIsAbsent(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Err: errors.New(`exec: "nft": executable file not found in $PATH`)}, "nft", "--version")
	if _, err := Version(context.Background(), rec); err == nil || !strings.Contains(err.Error(), "nft --version") {
		t.Errorf("Version error = %v, want one that names nft --version", err)
	}
}

func TestVersionFailsOnOutputThatItCannotRead(t *testing.T) {
	for _, out := range []string{"", "nftables\n", "nftables v1.0 (x)\n", "garbage\n"} {
		rec := execx.NewRecorder(t)
		rec.Script(execx.Result{Output: []byte(out)}, "nft", "--version")
		if res, err := Version(context.Background(), rec); err == nil {
			t.Errorf("Version(%q) = %+v, want an error", out, res)
		}
	}
}

func TestApplySendsTheScriptOnStandardInput(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{}, "nft", "-f", "-")
	if err := Apply(context.Background(), rec, "add table inet hydrascale\n"); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	calls := rec.Calls()
	if len(calls) != 1 || calls[0].String() != "nft -f -" || string(calls[0].Stdin) != "add table inet hydrascale\n" {
		t.Errorf("calls = %+v, want one call of nft -f - with the script on standard input", calls)
	}
}

func TestApplyReturnsTheOutputOfAFailedWrite(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte("Error: syntax error"), Err: errors.New("exit status 1")}, "nft", "-f", "-")
	err := Apply(context.Background(), rec, "bad")
	if err == nil || !strings.Contains(err.Error(), "Error: syntax error") {
		t.Errorf("Apply error = %v, want one that holds the output of nft", err)
	}
}

func TestCheckRunsTheScriptWithTheCheckOption(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{}, "nft", "-c", "-f", "-")
	if err := Check(context.Background(), rec, PreflightScript); err != nil {
		t.Fatalf("Check: %v", err)
	}
	calls := rec.Calls()
	if len(calls) != 1 || calls[0].String() != "nft -c -f -" || string(calls[0].Stdin) != PreflightScript {
		t.Errorf("calls = %+v, want one call of nft -c -f - with the preflight script", calls)
	}
}

func TestCheckReturnsTheKernelErrorOfNft(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte("Error: Could not process rule: Operation not supported"), Err: errors.New("exit status 1")}, "nft", "-c", "-f", "-")
	err := Check(context.Background(), rec, PreflightScript)
	if err == nil || !strings.Contains(err.Error(), "Operation not supported") {
		t.Errorf("Check error = %v, want one that holds the output of nft", err)
	}
}

const tableJSON = `{"nftables":[{"metainfo":{"version":"1.0.9","json_schema_version":1}},
{"table":{"family":"inet","name":"hydrascale","handle":1}},
{"chain":{"family":"inet","table":"hydrascale","name":"forward","handle":1,"type":"filter","hook":"forward","prio":-10,"policy":"accept"}},
{"rule":{"family":"inet","table":"hydrascale","chain":"forward","handle":2,"comment":"hydrascale:abc","expr":[{"counter":{"packets":0,"bytes":0}}]}}]}`

func TestListTableReadsOneTableAsJSON(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte(tableJSON)}, "nft", "-j", "list", "table", "inet", "hydrascale")
	raw, ruleset, err := ListTable(context.Background(), rec, "inet", "hydrascale")
	if err != nil {
		t.Fatalf("ListTable: %v", err)
	}
	if string(raw) != tableJSON {
		t.Error("ListTable does not return the raw JSON")
	}
	if len(ruleset.Tables) != 1 || ruleset.Tables[0].Name != "hydrascale" || ruleset.Tables[0].Family != "inet" {
		t.Errorf("Tables = %+v", ruleset.Tables)
	}
	if len(ruleset.Chains) != 1 {
		t.Fatalf("Chains = %+v", ruleset.Chains)
	}
	c := ruleset.Chains[0]
	if c.Name != "forward" || c.Hook != "forward" || c.Priority != -10 || c.Policy != "accept" || c.Type != "filter" {
		t.Errorf("Chain = %+v", c)
	}
	if len(ruleset.Rules) != 1 || ruleset.Rules[0].Chain != "forward" || ruleset.Rules[0].Comment != "hydrascale:abc" {
		t.Errorf("Rules = %+v", ruleset.Rules)
	}
}

func TestListTableReportsAnAbsentTable(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte("Error: No such file or directory\nlist table inet hydrascale\n"), Err: errors.New("exit status 1")},
		"nft", "-j", "list", "table", "inet", "hydrascale")
	_, _, err := ListTable(context.Background(), rec, "inet", "hydrascale")
	if !errors.Is(err, ErrNoTable) {
		t.Errorf("ListTable error = %v, want ErrNoTable", err)
	}
}

func TestListTableFailsOnOtherErrorsAndBadJSON(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte("Error: Operation not permitted"), Err: errors.New("exit status 1")}, "nft", "-j", "list", "table", "inet", "a")
	if _, _, err := ListTable(context.Background(), rec, "inet", "a"); err == nil || errors.Is(err, ErrNoTable) {
		t.Errorf("error = %v, want a failure that is not ErrNoTable", err)
	}
	rec.Script(execx.Result{Output: []byte("not json")}, "nft", "-j", "list", "table", "inet", "b")
	if _, _, err := ListTable(context.Background(), rec, "inet", "b"); err == nil {
		t.Error("ListTable accepts output that is not JSON")
	}
}

func TestListRulesetReadsEveryTable(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte(tableJSON)}, "nft", "-j", "list", "ruleset")
	_, ruleset, err := ListRuleset(context.Background(), rec)
	if err != nil || len(ruleset.Chains) != 1 {
		t.Errorf("ListRuleset = %+v, %v", ruleset, err)
	}
}

func scriptPreflight(rec *execx.Recorder, version string, versionErr error, checkOut string, checkErr error) {
	rec.Script(execx.Result{Output: []byte(version), Err: versionErr}, "nft", "--version")
	rec.Script(execx.Result{Output: []byte(checkOut), Err: checkErr}, "nft", "-c", "-f", "-")
}

func TestPreflightPassesOnAHostWithASupportedNft(t *testing.T) {
	rec := execx.NewRecorder(t)
	scriptPreflight(rec, realVersion, nil, "", nil)
	if err := Preflight(context.Background(), rec); err != nil {
		t.Errorf("Preflight: %v", err)
	}
}

func TestPreflightNamesAMissingNft(t *testing.T) {
	rec := execx.NewRecorder(t)
	scriptPreflight(rec, "", errors.New("executable file not found in $PATH"), "", nil)
	err := Preflight(context.Background(), rec)
	if err == nil || !strings.Contains(err.Error(), "nft is missing or does not run") {
		t.Errorf("Preflight error = %v, want the missing nft named", err)
	}
}

func TestPreflightNamesAnOldVersion(t *testing.T) {
	rec := execx.NewRecorder(t)
	scriptPreflight(rec, "nftables v0.9.3 (Topsy)\n", nil, "", nil)
	err := Preflight(context.Background(), rec)
	if err == nil || !strings.Contains(err.Error(), "0.9.3") || !strings.Contains(err.Error(), MinimumVersion) {
		t.Errorf("Preflight error = %v, want the found version and the minimum named", err)
	}
	for _, c := range rec.Calls() {
		if c.Name == "nft" && len(c.Args) > 0 && c.Args[0] == "-c" {
			t.Error("Preflight runs the kernel check after a version failure")
		}
	}
}

func TestPreflightNamesTheKernelError(t *testing.T) {
	rec := execx.NewRecorder(t)
	scriptPreflight(rec, realVersion, nil, "Error: Could not process rule: Operation not supported", errors.New("exit status 1"))
	err := Preflight(context.Background(), rec)
	if err == nil || !strings.Contains(err.Error(), "Operation not supported") {
		t.Errorf("Preflight error = %v, want the output of nft", err)
	}
}

func TestDeleteTableRunsTheDeleteCommandAndTreatsAnAbsentTableAsSuccess(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{}, "nft", "delete", "table", "inet", "hydrascale")
	if err := DeleteTable(context.Background(), rec, "inet", "hydrascale"); err != nil {
		t.Errorf("DeleteTable = %v", err)
	}

	rec = execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte("Error: No such file or directory\n"), Err: errors.New("exit status 1")}, "nft", "delete", "table", "inet", "hydrascale")
	if err := DeleteTable(context.Background(), rec, "inet", "hydrascale"); err != nil {
		t.Errorf("DeleteTable of an absent table = %v", err)
	}

	rec = execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte("Error: Operation not permitted\n"), Err: errors.New("exit status 1")}, "nft", "delete", "table", "inet", "hydrascale")
	if err := DeleteTable(context.Background(), rec, "inet", "hydrascale"); err == nil {
		t.Error("DeleteTable hid a failure")
	}
}

func TestPreflightMarksAMissingNftAndAnOldNftForTheRefusal(t *testing.T) {
	rec := execx.NewRecorder(t)
	scriptPreflight(rec, "", &exec.Error{Name: "nft", Err: exec.ErrNotFound}, "", nil)
	if err := Preflight(context.Background(), rec); !errors.Is(err, ErrNftMissing) {
		t.Errorf("Preflight error = %v, want ErrNftMissing", err)
	}

	rec = execx.NewRecorder(t)
	scriptPreflight(rec, "nftables v0.9.3 (Topsy)\n", nil, "", nil)
	if err := Preflight(context.Background(), rec); !errors.Is(err, ErrNftTooOld) {
		t.Errorf("Preflight error = %v, want ErrNftTooOld", err)
	}
}

func TestPreflightMarksNeitherSentinelForAnNftThatFailsToRunOrAKernelRefusal(t *testing.T) {
	rec := execx.NewRecorder(t)
	scriptPreflight(rec, "", errors.New("signal: killed"), "", nil)
	err := Preflight(context.Background(), rec)
	if err == nil || errors.Is(err, ErrNftMissing) || errors.Is(err, ErrNftTooOld) {
		t.Errorf("Preflight error = %v, want an error with no sentinel", err)
	}

	rec = execx.NewRecorder(t)
	scriptPreflight(rec, realVersion, nil, "Error: Operation not supported", errors.New("exit status 1"))
	err = Preflight(context.Background(), rec)
	if err == nil || errors.Is(err, ErrNftMissing) || errors.Is(err, ErrNftTooOld) {
		t.Errorf("Preflight error = %v, want an error with no sentinel", err)
	}
}
