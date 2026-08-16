// Package worker runs the long-lived background tasks that keep the system
// self-healing: pushing incidents to the bureau within the sync SLA and
// recovering patrols whose terminals go dark. Each worker is context-driven so
// it can be cancelled cleanly, which makes the loops trivially testable.
package worker

import (
	"context"
	"time"

	"ecopatrol/internal/app"
)

// Worker is the common interface for runnable background loops.
type Worker interface {
	Run(ctx context.Context) error
}

// IncidentSyncWorker repeatedly flushes pending incidents to the bureau. On each
// tick it syncs whatever is outstanding, retrying failures until they succeed.
type IncidentSyncWorker struct {
	service  *app.Service
	interval time.Duration
}

// NewIncidentSyncWorker builds the sync loop with the given tick interval.
func NewIncidentSyncWorker(s *app.Service, interval time.Duration) *IncidentSyncWorker {
	return &IncidentSyncWorker{service: s, interval: interval}
}

// Interval returns the configured tick interval.
func (w *IncidentSyncWorker) Interval() time.Duration { return w.interval }

// Run blocks until ctx is cancelled, syncing incidents on every tick. It
// returns nil on cancellation and never returns an error otherwise, so callers
// can treat it as a forever-loop with a clean shutdown path.
func (w *IncidentSyncWorker) Run(ctx context.Context) error {
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	w.tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			w.tick(ctx)
		}
	}
}

func (w *IncidentSyncWorker) tick(ctx context.Context) {
	w.service.SyncIncidents(ctx)
}

// RecoveryWorker scans active patrols for stale terminals and triggers the
// takeover flow. Like the sync worker it is fully context-driven.
type RecoveryWorker struct {
	recovery *app.RecoveryService
	interval time.Duration
}

// NewRecoveryWorker builds the recovery loop.
func NewRecoveryWorker(r *app.RecoveryService, interval time.Duration) *RecoveryWorker {
	return &RecoveryWorker{recovery: r, interval: interval}
}

// Run blocks until ctx is cancelled, scanning on every tick.
func (w *RecoveryWorker) Run(ctx context.Context) error {
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	w.tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			w.tick(ctx)
		}
	}
}

func (w *RecoveryWorker) tick(ctx context.Context) {
	_, _ = w.recovery.ScanAndRecover(ctx)
}
