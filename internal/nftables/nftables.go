// Package nftables runs the nft command through an execx runner.
//
// The package is the one path from the daemon to nft. Each call is thin: it builds the
// argument list, runs it, and decodes the output. The package holds no rule text. The
// writer of the host table builds the text and passes it to Apply.
package nftables

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"hydrascale/internal/execx"
)

// Runner is the command runner that the package needs. It runs a command with no input
// and with an input on standard input.
type Runner interface {
	execx.Runner
	execx.InputRunner
}

// MinimumVersion is the oldest nft that the daemon accepts.
// nft 0.9.3 passes the kernel check but has no JSON output, which the daemon needs. See
// docs/site/get-started/requirements.md.
const MinimumVersion = "0.9.4"

// PreflightScript is the text that the preflight check sends to `nft -c -f -`. It holds a
// base chain at the priority of the daemon, so the kernel proves the table type, the
// hook, and a negative priority. The option -c changes nothing.
const PreflightScript = "add table inet hydrascale\n" +
	"add chain inet hydrascale forward { type filter hook forward priority -10; policy accept; }\n"

// ErrNoTable reports that the table that ListTable named does not exist.
var ErrNoTable = errors.New("the table does not exist")

// VersionResult is the outcome of one version check.
type VersionResult struct {
	Found     string
	Minimum   string
	Supported bool
}

var versionLine = regexp.MustCompile(`v(\d+)\.(\d+)\.(\d+)`)

func parseVersion(s string) ([3]int, error) {
	m := versionLine.FindStringSubmatch(s)
	if m == nil {
		return [3]int{}, fmt.Errorf("cannot read a version from %q", strings.TrimSpace(s))
	}
	var v [3]int
	for i := range v {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return [3]int{}, fmt.Errorf("cannot read a version from %q: %w", strings.TrimSpace(s), err)
		}
		v[i] = n
	}
	return v, nil
}

func formatVersion(v [3]int) string { return fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2]) }

// Version runs `nft --version` and compares the version with MinimumVersion.
// Version returns an error when the command fails or when the output holds no version.
func Version(ctx context.Context, r execx.Runner) (VersionResult, error) {
	out, err := r.Run(ctx, "nft", "--version")
	if err != nil {
		return VersionResult{}, fmt.Errorf("nft --version failed: %w", err)
	}
	first, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	found, err := parseVersion(first)
	if err != nil {
		return VersionResult{}, fmt.Errorf("nft --version: %w", err)
	}
	min, err := parseVersion("v" + MinimumVersion)
	if err != nil {
		return VersionResult{}, err
	}
	return VersionResult{Found: formatVersion(found), Minimum: MinimumVersion, Supported: !less(found, min)}, nil
}

func less(a, b [3]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// Apply writes script with `nft -f -`. The kernel applies the whole text as one
// transaction. Apply returns an error that holds the output of nft when the write fails.
func Apply(ctx context.Context, r execx.InputRunner, script string) error {
	return runScript(ctx, r, script, "-f", "-")
}

// Check runs script through `nft -c -f -`. The option -c checks the text against the
// kernel and changes nothing. Check returns an error that holds the output of nft.
func Check(ctx context.Context, r execx.InputRunner, script string) error {
	return runScript(ctx, r, script, "-c", "-f", "-")
}

func runScript(ctx context.Context, r execx.InputRunner, script string, args ...string) error {
	out, err := r.RunInput(ctx, []byte(script), "nft", args...)
	if err != nil {
		return fmt.Errorf("nft %s failed: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Table is one table of a ruleset.
type Table struct {
	Family string `json:"family"`
	Name   string `json:"name"`
}

// Chain is one chain of a ruleset. Hook, Type, Priority, and Policy are empty or zero for
// a chain that is not a base chain.
type Chain struct {
	Family   string `json:"family"`
	Table    string `json:"table"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	Hook     string `json:"hook"`
	Priority int    `json:"prio"`
	Policy   string `json:"policy"`
}

// Rule is one rule of a ruleset. Expr holds the expressions as raw JSON.
type Rule struct {
	Family  string            `json:"family"`
	Table   string            `json:"table"`
	Chain   string            `json:"chain"`
	Comment string            `json:"comment"`
	Expr    []json.RawMessage `json:"expr"`
}

// UsesXT reports whether the rule holds an expression of the type xt. The program
// iptables-nft writes a target such as MARK or MASQUERADE as an xt expression, and a
// program that writes nftables natively never does.
func (r Rule) UsesXT() bool {
	for _, e := range r.Expr {
		var one map[string]json.RawMessage
		if json.Unmarshal(e, &one) == nil {
			if _, ok := one["xt"]; ok {
				return true
			}
		}
	}
	return false
}

// JumpTargets returns the chain that each jump or goto statement of the rule names, in the
// order of the rule.
func (r Rule) JumpTargets() []string {
	var targets []string
	for _, e := range r.Expr {
		var one map[string]struct {
			Target string `json:"target"`
		}
		if json.Unmarshal(e, &one) != nil {
			continue
		}
		for _, kind := range []string{"jump", "goto"} {
			if v, ok := one[kind]; ok && v.Target != "" {
				targets = append(targets, v.Target)
			}
		}
	}
	return targets
}

// Drops reports whether the rule holds the verdict drop.
func (r Rule) Drops() bool {
	for _, e := range r.Expr {
		var one map[string]json.RawMessage
		if json.Unmarshal(e, &one) == nil {
			if _, ok := one["drop"]; ok {
				return true
			}
		}
	}
	return false
}

// Ruleset is the decoded form of the JSON that `nft -j` prints.
type Ruleset struct {
	Tables []Table
	Chains []Chain
	Rules  []Rule
}

// Decode reads the JSON that `nft -j list` printed. A test uses it to read a captured
// listing.
func Decode(raw []byte) (Ruleset, error) { return decode(raw) }

// decode reads the JSON of `nft -j list`.
func decode(raw []byte) (Ruleset, error) {
	var doc struct {
		Items []struct {
			Table *Table `json:"table"`
			Chain *Chain `json:"chain"`
			Rule  *Rule  `json:"rule"`
		} `json:"nftables"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return Ruleset{}, fmt.Errorf("read the JSON of nft: %w", err)
	}
	var rs Ruleset
	for _, it := range doc.Items {
		switch {
		case it.Table != nil:
			rs.Tables = append(rs.Tables, *it.Table)
		case it.Chain != nil:
			rs.Chains = append(rs.Chains, *it.Chain)
		case it.Rule != nil:
			rs.Rules = append(rs.Rules, *it.Rule)
		}
	}
	return rs, nil
}

func list(ctx context.Context, r execx.Runner, args ...string) ([]byte, Ruleset, error) {
	out, err := r.Run(ctx, "nft", args...)
	if err != nil {
		if strings.Contains(string(out), "No such file or directory") {
			return nil, Ruleset{}, fmt.Errorf("nft %s: %w", strings.Join(args, " "), ErrNoTable)
		}
		return nil, Ruleset{}, fmt.Errorf("nft %s failed: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	rs, err := decode(out)
	if err != nil {
		return nil, Ruleset{}, err
	}
	return out, rs, nil
}

// ListTable runs `nft -j list table <family> <name>` and returns the raw JSON and the
// decoded form. ListTable returns an error that wraps ErrNoTable when the table is absent.
func ListTable(ctx context.Context, r execx.Runner, family, name string) ([]byte, Ruleset, error) {
	return list(ctx, r, "-j", "list", "table", family, name)
}

// ListRuleset runs `nft -j list ruleset` and returns the raw JSON and the decoded form.
// The command changes nothing.
func ListRuleset(ctx context.Context, r execx.Runner) ([]byte, Ruleset, error) {
	return list(ctx, r, "-j", "list", "ruleset")
}

// ErrNftMissing marks a Preflight failure because the host holds no nft program.
// ErrNftTooOld marks a Preflight failure because nft is older than MinimumVersion.
// Both are decided refusals: a restart does not change the program.
var (
	ErrNftMissing = errors.New("nft is missing")
	ErrNftTooOld  = errors.New("nft is too old")
)

// Preflight checks that the host can run the nftables backend. It runs `nft --version`
// and then `nft -c -f -` on PreflightScript. Preflight changes nothing on the host.
// Preflight returns an error that names the missing program, the version that it found, or
// the output of nft.
func Preflight(ctx context.Context, r Runner) error {
	res, err := Version(ctx, r)
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("the nftables backend needs nft, and nft is missing or does not run: %w: %w", ErrNftMissing, err)
		}
		return fmt.Errorf("the nftables backend needs nft, and nft is missing or does not run: %w", err)
	}
	if !res.Supported {
		return fmt.Errorf("the nftables backend needs nft %s or later, and the host holds nft %s: %w", res.Minimum, res.Found, ErrNftTooOld)
	}
	if err := Check(ctx, r, PreflightScript); err != nil {
		return fmt.Errorf("the kernel refuses the table of the nftables backend: %w", err)
	}
	return nil
}

// DeleteTable runs `nft delete table <family> <name>`. DeleteTable treats an absent table
// as success, because an operator who already removed it reached the wanted result. It
// returns an error that holds the output of nft for any other failure.
func DeleteTable(ctx context.Context, r execx.Runner, family, name string) error {
	out, err := r.Run(ctx, "nft", "delete", "table", family, name)
	if err == nil || strings.Contains(string(out), "No such file or directory") {
		return nil
	}
	return fmt.Errorf("nft delete table %s %s failed: %w: %s", family, name, err, strings.TrimSpace(string(out)))
}
