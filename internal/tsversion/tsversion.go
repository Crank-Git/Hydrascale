// Package tsversion checks that the tailscaled on the host is not older than the first
// version that holds the fixes of TS-2026-014 to TS-2026-017.
package tsversion

import (
	"context"
	"errors"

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

// Check runs `tailscaled --version` through r and compares the version with Minimum.
func Check(ctx context.Context, r execx.Runner) (Result, error) {
	return Result{}, errors.New("not implemented")
}
