package access

import (
	"context"
	"errors"
	"strings"
	"testing"

	"hydrascale/internal/execx"
)

var listTableArgs = []string{"-j", "list", "table", "inet", "hydrascale"}

var absentTable = execx.Result{
	Output: []byte("Error: No such file or directory\nlist table inet hydrascale\n"),
	Err:    errors.New("exit status 1"),
}

// tableJSON returns the output of `nft -j list table` for a table whose four chains hold
// the marker rule. The two NAT chains hold the mark of the forward chain.
func tableJSON(forwardMark, inputMark string) execx.Result {
	rule := func(chain, mark string) string {
		return `{"rule":{"family":"inet","table":"hydrascale","chain":"` + chain + `","handle":2,"comment":"hydrascale:` + mark + `","expr":[]}}`
	}
	return execx.Result{Output: []byte(`{"nftables":[{"metainfo":{"version":"1.0.9"}},` +
		`{"table":{"family":"inet","name":"hydrascale","handle":1}},` +
		`{"chain":{"family":"inet","table":"hydrascale","name":"forward","handle":1,"type":"filter","hook":"forward","prio":-10,"policy":"accept"}},` +
		rule("forward", forwardMark) + `,` +
		`{"chain":{"family":"inet","table":"hydrascale","name":"input","handle":2,"type":"filter","hook":"input","prio":-10,"policy":"accept"}},` +
		rule("input", inputMark) + `,` +
		`{"chain":{"family":"inet","table":"hydrascale","name":"prerouting","handle":3,"type":"nat","hook":"prerouting","prio":-100,"policy":"accept"}},` +
		rule("prerouting", forwardMark) + `,` +
		`{"chain":{"family":"inet","table":"hydrascale","name":"postrouting","handle":4,"type":"nat","hook":"postrouting","prio":100,"policy":"accept"}},` +
		rule("postrouting", forwardMark) + `]}`)}
}

func nftCompiledFixture(t *testing.T) Compiled {
	t.Helper()
	c := mustNft(t, RuleSet{Rules: []Rule{{From: "alpha", To: "beta"}}}, nftTestTopology())
	return Compiled{Nft: &c}
}

func TestNftApplyWritesTheScriptOnStandardInputWhenTheTableIsAbsent(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(absentTable, "nft", listTableArgs...)
	rec.Script(execx.Result{}, "nft", "-f", "-")
	c := nftCompiledFixture(t)

	res, err := (&NftWriter{Runner: rec}).Apply(context.Background(), c)
	if err != nil || !res.Wrote {
		t.Fatalf("Apply = %+v, %v; want a write", res, err)
	}
	calls := rec.Calls()
	if len(calls) != 2 || string(calls[1].Stdin) != c.Nft.Script() {
		t.Fatalf("calls = %v; want one read and one write of the script", calls)
	}
}

func TestNftApplyWritesNothingWhenBothMarkersHoldTheFingerprint(t *testing.T) {
	c := nftCompiledFixture(t)
	rec := execx.NewRecorder(t)
	rec.Script(tableJSON(c.Nft.Fingerprint(), c.Nft.Fingerprint()), "nft", listTableArgs...)

	res, err := (&NftWriter{Runner: rec}).Apply(context.Background(), c)
	if err != nil || res.Wrote {
		t.Fatalf("Apply = %+v, %v; want no write", res, err)
	}
	if n := len(rec.Calls()); n != 1 {
		t.Errorf("ran %d commands, want the one read", n)
	}
}

func TestNftApplyWritesWhenOneChainHoldsAnotherFingerprint(t *testing.T) {
	c := nftCompiledFixture(t)
	rec := execx.NewRecorder(t)
	rec.Script(tableJSON(c.Nft.Fingerprint(), "0123456789abcdef"), "nft", listTableArgs...)
	rec.Script(execx.Result{}, "nft", "-f", "-")

	res, err := (&NftWriter{Runner: rec}).Apply(context.Background(), c)
	if err != nil || !res.Wrote {
		t.Fatalf("Apply = %+v, %v; want a write", res, err)
	}
}

func TestNftApplyReturnsTheOutputOfAFailedWriteAndLeavesThePreviousTable(t *testing.T) {
	c := nftCompiledFixture(t)
	rec := execx.NewRecorder(t)
	rec.Script(tableJSON("0123456789abcdef", "0123456789abcdef"), "nft", listTableArgs...)
	rec.Script(execx.Result{Output: []byte("Error: Could not process rule: No such file or directory\n"), Err: errors.New("exit status 1")}, "nft", "-f", "-")

	res, err := (&NftWriter{Runner: rec}).Apply(context.Background(), c)
	if err == nil || !strings.Contains(err.Error(), "Could not process rule") {
		t.Fatalf("Apply error = %v, want the output of nft", err)
	}
	if res.Wrote {
		t.Error("Apply reported a write for a failed write")
	}
	// The script holds no delete command, so the kernel keeps the table when the
	// transaction fails. A delete in the same text would remove the table first.
	for _, c := range rec.Calls() {
		if strings.Contains(string(c.Stdin), "delete") {
			t.Errorf("the script holds a delete command:\n%s", c.Stdin)
		}
	}
}

func TestNftApplyReturnsAFailedRead(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte("Error: Operation not permitted\n"), Err: errors.New("exit status 1")}, "nft", listTableArgs...)
	if _, err := (&NftWriter{Runner: rec}).Apply(context.Background(), nftCompiledFixture(t)); err == nil {
		t.Error("Apply hid a failed read")
	}
}

func TestNftApplyRefusesACompiledSetWithNoNftRules(t *testing.T) {
	if _, err := (&NftWriter{Runner: execx.NewRecorder(t)}).Apply(context.Background(), Compiled{}); err == nil {
		t.Error("Apply accepted a set with no nftables rules")
	}
}

func TestNftCheckReportsEachChainThatDiffers(t *testing.T) {
	c := nftCompiledFixture(t)
	rec := execx.NewRecorder(t)
	rec.Script(absentTable, "nft", listTableArgs...)
	diffs, err := (&NftWriter{Runner: rec}).Check(context.Background(), c)
	if err != nil || len(diffs) != 4 {
		t.Fatalf("Check = %v, %v; want four differences", diffs, err)
	}

	rec = execx.NewRecorder(t)
	rec.Script(tableJSON(c.Nft.Fingerprint(), c.Nft.Fingerprint()), "nft", listTableArgs...)
	diffs, err = (&NftWriter{Runner: rec}).Check(context.Background(), c)
	if err != nil || len(diffs) != 0 {
		t.Fatalf("Check = %v, %v; want no difference", diffs, err)
	}
}

func TestNftTeardownDeletesTheWholeTable(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{}, "nft", "delete", "table", "inet", "hydrascale")
	if err := (&NftWriter{Runner: rec}).Teardown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestNftTeardownTreatsAnAbsentTableAsSuccess(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(absentTable, "nft", "delete", "table", "inet", "hydrascale")
	if err := (&NftWriter{Runner: rec}).Teardown(context.Background()); err != nil {
		t.Errorf("Teardown of an absent table = %v, want nil", err)
	}
}

func TestNftTeardownReturnsAnotherFailure(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte("Error: Operation not permitted\n"), Err: errors.New("exit status 1")}, "nft", "delete", "table", "inet", "hydrascale")
	if err := (&NftWriter{Runner: rec}).Teardown(context.Background()); err == nil {
		t.Error("Teardown hid a failure")
	}
}
