package access

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"hydrascale/internal/execx"
	"hydrascale/internal/nftables"
)

// NftWriter writes the compiled rule set into the table inet hydrascale.
// It implements the same ability as Writer for the nftables backend.
type NftWriter struct {
	// Runner runs every command that the NftWriter sends to the host. A test replaces
	// Runner with an execx.Recorder and asserts the argument list and the standard input.
	Runner CommandRunner
}

// NewNftWriter returns an NftWriter that runs each command on the host.
func NewNftWriter() *NftWriter {
	return &NftWriter{Runner: execx.OSRunner{}}
}

func (w *NftWriter) runner() CommandRunner {
	if w.Runner == nil {
		return execx.OSRunner{}
	}
	return w.Runner
}

// nftChains lists the chains that carry a marker rule.
var nftChains = []string{NftChainForward, NftChainInput, NftChainPrerouting, NftChainPostrouting}

// Apply makes the table hold the compiled rule set of c.Nft.
// Apply writes only when the marker rule of a chain differs from the compiled
// fingerprint or when a chain is absent (FR-nft-20). A failed write leaves the previous
// table, because the kernel applies the text as one transaction (FR-nft-18). The result
// holds no jump placement, because the table holds no jump rule.
// Apply returns an error when c holds no nftables rules or when a command fails.
func (w *NftWriter) Apply(ctx context.Context, c Compiled) (Result, error) {
	if c.Nft == nil {
		return Result{}, errors.New("the nftables writer received no compiled nftables rules")
	}
	want := c.Nft.Fingerprint()
	live, err := w.liveFingerprints(ctx)
	if err != nil {
		return Result{}, err
	}
	if tableCurrent(live, want) {
		return Result{}, nil
	}
	if err := nftables.Apply(ctx, w.runner(), c.Nft.Script()); err != nil {
		return Result{}, err
	}
	return Result{Wrote: true}, nil
}

// Check returns each difference between the table and the compiled rule set, as one
// sentence each. Check reads the table and writes nothing.
// Check returns an error when the read fails, because a failed read states no difference.
func (w *NftWriter) Check(ctx context.Context, c Compiled) ([]string, error) {
	if c.Nft == nil {
		return nil, errors.New("the nftables writer received no compiled nftables rules")
	}
	want := c.Nft.Fingerprint()
	live, err := w.liveFingerprints(ctx)
	if err != nil {
		return nil, err
	}
	var diffs []string
	for _, chain := range nftChains {
		switch live[chain] {
		case want:
		case "":
			diffs = append(diffs, fmt.Sprintf("write chain %s: the host holds no chain or no marker rule", chain))
		default:
			diffs = append(diffs, fmt.Sprintf("write chain %s: the chain holds rule set %s, the configuration file compiles to %s",
				chain, live[chain], want))
		}
	}
	return diffs, nil
}

// Teardown removes the table as a whole (FR-nft-21). It treats an absent table as
// success.
func (w *NftWriter) Teardown(ctx context.Context) error {
	return nftables.DeleteTable(ctx, w.runner(), NftFamily, NftTable)
}

// liveFingerprints returns the fingerprint that the marker rule of each chain holds.
// A chain that the host does not hold, and a chain with no marker rule, gets an empty
// string, therefore the writer writes it.
func (w *NftWriter) liveFingerprints(ctx context.Context) (map[string]string, error) {
	found := make(map[string]string, len(nftChains))
	_, rs, err := nftables.ListTable(ctx, w.runner(), NftFamily, NftTable)
	if err != nil {
		if errors.Is(err, nftables.ErrNoTable) {
			return found, nil
		}
		return nil, err
	}
	for _, rule := range rs.Rules {
		if mark, ok := cutMarker(rule.Comment); ok {
			found[rule.Chain] = mark
		}
	}
	return found, nil
}

// cutMarker returns the fingerprint of a marker comment.
func cutMarker(comment string) (string, bool) {
	return strings.CutPrefix(comment, markerPrefix)
}

// tableCurrent reports whether every chain of the table holds the marker rule of want.
func tableCurrent(live map[string]string, want string) bool {
	for _, chain := range nftChains {
		if live[chain] != want {
			return false
		}
	}
	return true
}
