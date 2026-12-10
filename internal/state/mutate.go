package state

import (
	"context"
	"fmt"
	"time"

	"github.com/Szmelc-INC/pipefire/internal/pw"
)

// Mutator runs mutations snapshot-first. Every Apply:
//  1. captures and saves a snapshot of the current graph,
//  2. runs the actions in order,
//  3. on the first failure, re-reads the graph and restores the snapshot
//     (best effort) so a half-applied change does not stay behind.
type Mutator struct {
	B      *pw.Backend
	Store  Store
	DryRun bool
	Now    func() time.Time
}

// Result describes what Apply did.
type Result struct {
	DryRun     bool     `json:"dry_run"`
	SnapshotID string   `json:"snapshot_id,omitempty"`
	Planned    []Action `json:"planned"`
	Applied    []string `json:"applied"`
	Failed     string   `json:"failed,omitempty"`
	Error      string   `json:"error,omitempty"`
	RolledBack bool     `json:"rolled_back"`
	Rollback   []string `json:"rollback_errors,omitempty"`
}

// Apply executes actions against g as described on Mutator.
func (m Mutator) Apply(ctx context.Context, reason string, g *pw.Graph, actions []Action) (*Result, error) {
	res := &Result{DryRun: m.DryRun, Planned: actions}
	if m.DryRun || len(actions) == 0 {
		return res, nil
	}
	now := time.Now
	if m.Now != nil {
		now = m.Now
	}
	snap := Capture(g, reason, now())
	if _, err := m.Store.Save(snap); err != nil {
		return res, fmt.Errorf("snapshot before %s failed, nothing changed: %w", reason, err)
	}
	res.SnapshotID = snap.ID
	for _, a := range actions {
		if err := a.Run(ctx); err != nil {
			res.Failed = a.Desc
			res.Error = pw.Translate(err).Summary
			m.rollback(ctx, snap, res)
			return res, fmt.Errorf("%s: %w", a.Desc, err)
		}
		res.Applied = append(res.Applied, a.Desc)
	}
	return res, nil
}

func (m Mutator) rollback(ctx context.Context, snap *Snapshot, res *Result) {
	if len(res.Applied) == 0 {
		return
	}
	g, err := m.B.Dump(ctx)
	if err != nil {
		res.Rollback = append(res.Rollback, "re-read graph: "+pw.Translate(err).Summary)
		return
	}
	plan, _ := RestorePlan(snap, g, m.B)
	for _, a := range plan {
		if err := a.Run(ctx); err != nil {
			res.Rollback = append(res.Rollback, a.Desc+": "+pw.Translate(err).Summary)
		}
	}
	res.RolledBack = len(res.Rollback) == 0
}
