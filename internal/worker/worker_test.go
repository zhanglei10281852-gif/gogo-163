package worker

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"ecopatrol/internal/app"
	"ecopatrol/internal/domain"
	"ecopatrol/internal/store"
)

// testClock is a thread-safe controllable clock for worker tests.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}
func (c *testClock) set(t time.Time)         { c.mu.Lock(); c.now = t; c.mu.Unlock() }
func (c *testClock) advance(d time.Duration) { c.mu.Lock(); c.now = c.now.Add(d); c.mu.Unlock() }

// flakySyncer fails the first failUntil calls, then succeeds.
type flakySyncer struct {
	mu        sync.Mutex
	calls     int
	failUntil int
}

func (f *flakySyncer) Sync(_ context.Context, _ domain.Incident) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.calls <= f.failUntil {
		return errors.New("bureau unreachable")
	}
	return nil
}

func waitFor(timeout time.Duration, fn func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return fn()
}

func TestIncidentSyncWorker_MarksSynced(t *testing.T) {
	st := store.New()
	svc := app.New(st, app.WithSLA(2*time.Minute)) // real clock, local bureau
	inc, _, _ := svc.ReportIncident(domain.Incident{
		Type: domain.IncidentFire, Coord: domain.Coord{Lat: 30, Lng: 100}, At: time.Now(),
		Photo: &domain.Photo{Data: []byte("png"), Coord: domain.Coord{Lat: 30, Lng: 100}, At: time.Now()},
	})

	w := NewIncidentSyncWorker(svc, 20*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = w.Run(ctx) }()

	if !waitFor(2*time.Second, func() bool {
		got, _ := st.Incident(inc.ID)
		return got.Status == domain.IncidentSynced
	}) {
		t.Fatal("incident was not synced in time")
	}
}

func TestIncidentSyncWorker_RetryThenSucceed(t *testing.T) {
	st := store.New()
	syncer := &flakySyncer{failUntil: 3}
	svc := app.New(st, app.WithSyncer(syncer), app.WithSLA(2*time.Minute))
	inc, _, _ := svc.ReportIncident(domain.Incident{
		Type: domain.IncidentFire, Coord: domain.Coord{Lat: 30, Lng: 100}, At: time.Now(),
		Photo: &domain.Photo{Data: []byte("png"), Coord: domain.Coord{Lat: 30, Lng: 100}, At: time.Now()},
	})

	w := NewIncidentSyncWorker(svc, 15*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = w.Run(ctx) }()

	// The worker retries past the flaky failures and eventually recovers.
	if !waitFor(3*time.Second, func() bool {
		got, _ := st.Incident(inc.ID)
		return got.Status == domain.IncidentSynced && got.SyncAttempts >= 3
	}) {
		got, _ := st.Incident(inc.ID)
		t.Fatalf("incident not recovered: status=%s attempts=%d", got.Status, got.SyncAttempts)
	}
}

func TestRecoveryWorker_TriggersTakeover(t *testing.T) {
	clk := &testClock{now: time.UnixMilli(1_000_000)}
	st := store.New()
	svc := app.New(st, app.WithClock(clk), app.WithSyncer(app.LocalBureauSyncer{}))
	rec := app.NewRecovery(st, clk, 5*time.Minute)

	route := svc.AddRoute(domain.Route{Path: []domain.Coord{
		{Lat: 30.0, Lng: 100.000}, {Lat: 30.0, Lng: 100.010}, {Lat: 30.0, Lng: 100.020},
	}})
	termV := svc.RegisterTerminal(domain.Terminal{ID: "termV", RangerID: "RV"})
	termN := svc.RegisterTerminal(domain.Terminal{ID: "termN", RangerID: "RN"})
	victim, _ := svc.AssignTask(domain.Task{RouteID: route.ID, TerminalID: termV.ID, StationID: "S1"})
	neighbour, _ := svc.AssignTask(domain.Task{RouteID: route.ID, TerminalID: termN.ID, StationID: "S2"})
	_, _, _ = svc.SubmitCheckIn(domain.CheckIn{TaskID: victim.ID, ClientRef: "v1", Coord: domain.Coord{Lat: 30.0, Lng: 100.001}, At: clk.Now()})
	_, _, _ = svc.SubmitCheckIn(domain.CheckIn{TaskID: neighbour.ID, ClientRef: "n1", Coord: domain.Coord{Lat: 30.0, Lng: 100.011}, At: clk.Now()})

	// Advance time so the victim is stale, then keep the neighbour fresh.
	clk.advance(6 * time.Minute)
	_ = svc.Heartbeat("termN")

	w := NewRecoveryWorker(rec, 20*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = w.Run(ctx) }()

	if !waitFor(2*time.Second, func() bool {
		return len(st.RecoveryEvents()) > 0
	}) {
		t.Fatal("recovery worker did not trigger takeover in time")
	}
	v, _ := st.Task(victim.ID)
	if v.Status != domain.TaskInterrupted {
		t.Fatalf("victim status=%s want interrupted", v.Status)
	}
	tk := st.Takeovers()
	if len(tk) != 1 || tk[0].ToTask != neighbour.ID {
		t.Fatalf("expected takeover to neighbour, got %+v", tk)
	}
}

func TestWorker_ContextCancellation(t *testing.T) {
	st := store.New()
	svc := app.New(st)
	w := NewIncidentSyncWorker(svc, time.Second)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error on cancel: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not stop on context cancellation")
	}
}
