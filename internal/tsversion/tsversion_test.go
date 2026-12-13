package tsversion

import (
	"context"
	"errors"
	"testing"

	"github.com/Crank-Git/Hydrascale/internal/execx"
)

const realOutput = "1.106.5\n  tailscale commit: 051131ddb8d04fc5d29b248c27f5705ca55266d7\n  long version: 1.106.5-t051131ddb-g8132bfeb0\n  go version: go1.27.4\n"

func TestCheckAcceptsTheMinimumAndNewerVersions(t *testing.T) {
	for _, out := range []string{"1.104.4\n", "1.106.5\n", realOutput, "1.106.5-t1234abcd\n", "1.200.0\n", "2.0.0\n"} {
		rec := execx.NewRecorder(t)
		rec.Script(execx.Result{Output: []byte(out)}, "tailscaled", "--version")
		res, err := Check(context.Background(), rec)
		if err != nil {
			t.Errorf("Check(%q) returns the error %v", out, err)
			continue
		}
		if !res.Safe {
			t.Errorf("Check(%q) reports %s as unsafe", out, res.Found)
		}
	}
}

func TestCheckRejectsAVersionOlderThanTheMinimum(t *testing.T) {
	for _, out := range []string{"1.104.3\n", "1.99.9\n", "0.9.0\n", "1.103.20-t1234abcd\n"} {
		rec := execx.NewRecorder(t)
		rec.Script(execx.Result{Output: []byte(out)}, "tailscaled", "--version")
		res, err := Check(context.Background(), rec)
		if err != nil {
			t.Errorf("Check(%q) returns the error %v", out, err)
			continue
		}
		if res.Safe {
			t.Errorf("Check(%q) reports %s as safe", out, res.Found)
		}
		if res.Minimum != "1.104.4" {
			t.Errorf("Check(%q) minimum = %q, want 1.104.4", out, res.Minimum)
		}
	}
}

func TestCheckReportsTheFoundVersionWithoutTheSuffix(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Output: []byte("1.104.3-t1234abcd\n")}, "tailscaled", "--version")
	res, err := Check(context.Background(), rec)
	if err != nil || res.Found != "1.104.3" {
		t.Errorf("Check = %+v, %v; want Found 1.104.3", res, err)
	}
}

func TestCheckFailsOnOutputThatItCannotRead(t *testing.T) {
	for _, out := range []string{"", "\n", "unknown\n", "v1.106.5\n", "1.106\n", "tailscaled 1.106.5\n"} {
		rec := execx.NewRecorder(t)
		rec.Script(execx.Result{Output: []byte(out)}, "tailscaled", "--version")
		if res, err := Check(context.Background(), rec); err == nil {
			t.Errorf("Check(%q) = %+v, want an error", out, res)
		}
	}
}

func TestCheckFailsWhenTheCommandFails(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{Err: errors.New("not found")}, "tailscaled", "--version")
	if _, err := Check(context.Background(), rec); err == nil {
		t.Error("Check returns no error for a failed command")
	}
}
