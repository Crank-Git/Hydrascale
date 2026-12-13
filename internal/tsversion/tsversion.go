// Package tsversion checks that the tailscaled on the host is not older than the first
// version that holds the fixes of TS-2026-014 to TS-2026-017.
package tsversion

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"hydrascale/internal/execx"
)

// Minimum is the oldest tailscaled version that the daemon accepts without a warning.
const Minimum = "1.104.4"

// Result is the outcome of one version check.
type Result struct {
	Found   string
	Minimum string
	Safe    bool
}

// versionLine matches a first line that is a version, with an optional suffix such as
// -t1234abcd. Output that does not match is unknown, and an unknown version never passes.
var versionLine = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)(?:[-+].*)?$`)

// parse returns the three numbers of the version on the first line of the output of
// `tailscaled --version`. The lines after the first hold commit hashes and the Go version.
func parse(output []byte) ([3]int, error) {
	first, _, _ := strings.Cut(strings.TrimSpace(string(output)), "\n")
	m := versionLine.FindStringSubmatch(strings.TrimSpace(first))
	if m == nil {
		return [3]int{}, fmt.Errorf("cannot read a version from the first line %q", first)
	}
	var v [3]int
	for i := range v {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return [3]int{}, fmt.Errorf("cannot read a version from the first line %q: %w", first, err)
		}
		v[i] = n
	}
	return v, nil
}

func format(v [3]int) string {
	return fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2])
}

// Check runs `tailscaled --version` through r and compares the version with Minimum.
// Check returns an error when the command fails or when the output holds no version.
func Check(ctx context.Context, r execx.Runner) (Result, error) {
	out, err := r.Run(ctx, "tailscaled", "--version")
	if err != nil {
		return Result{}, fmt.Errorf("tailscaled --version failed: %w", err)
	}
	found, err := parse(out)
	if err != nil {
		return Result{}, fmt.Errorf("tailscaled --version: %w", err)
	}
	min, err := parse([]byte(Minimum))
	if err != nil {
		return Result{}, err
	}
	return Result{Found: format(found), Minimum: Minimum, Safe: !less(found, min)}, nil
}

func less(a, b [3]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}
