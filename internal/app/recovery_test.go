package app

import (
	"context"
	"testing"
	"time"

	"ecopatrol/internal/domain"
	"ecopatrol/internal/store"
)

func recoveryHarness(t *testing.T) (*store.Store, *fakeClock, *Service, *RecoveryService) {
	t.Helper()
	clk := &fakeClock{now: time.UnixMilli(1_000_000)}
	st := store.New()
	svc := New(st, WithClock(clk), WithSyncer(LocalBureauSyncer{}))
	rec := NewRecovery(st, clk, 5*time.Minute)
	return st, clk, svc, rec
}

func TestRecovery_DeviceDisconnect_TakeoverNearest(t *testing.T) {
	st, _, svc, rec := recoveryHarness(t)
	route := svc.AddRoute(domain.Route{Path: []domain.Coord{
		{Lat: 30.0, Lng: 100.000}, {Lat: 30.0, Lng: 100.010}, {Lat: 30.0, Lng: 100.020},
	}})

	// Victim has reached the first vertex; a neighbour is patrolling nearby.
	victim := setupPatrolTask(svc, route, "termV", "S1", domain.Coord{Lat: 30.0, Lng: 100.001}, "v1")
	neighbour := setupPatrolTask(svc, route, "termN", "S2", domain.Coord{Lat: 30.0, Lng: 100.011}, "n1")

	ev, err := rec.HandleDeviceDisconnect(victim.ID)
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if ev.Type != domain.RecoveryTakeover || ev.TakeoverTaskID != neighbour.ID {
		t.Fatalf("expected takeover to neighbour, got %+v", ev)
	}
	if ev.Segments != 2 {
		t.Fatalf("expected 2 remaining segments, got %d", ev.Segments)
	}

	// Victim is interrupted and its terminal is offline.
	v, _ := st.Task(victim.ID)
	if v.Status != domain.TaskInterrupted {
		t.Fatalf("victim status=%s want interrupted", v.Status)
	}
	tm, _ := st.Terminal("termV")
	if tm.Status != domain.TerminalOffline {
		t.Fatalf("victim terminal status=%s want offline", tm.Status)
	}

	// Neighbour inherited the remaining segments.
	nb, _ := st.Task(neighbour.ID)
	if len(nb.TakeoverSegments) != 2 {
		t.Fatalf("neighbour should inherit 2 segments, got %d", len(nb.TakeoverSegments))
	}
	// A takeover record and a chief notification were raised.
	if len(st.Takeovers()) != 1 || len(st.Notifications()) != 1 {
		t.Fatalf("expected 1 takeover and 1 notification, got %d/%d", len(st.Takeovers()), len(st.Notifications()))
	}
	// LastSeenAt backtracks from the last positioning point.
	if !ev.LastSeenAt.Equal(v.LastSeenAt) {
		t.Fatalf("backtrack LastSeenAt=%v want %v", ev.LastSeenAt, v.LastSeenAt)
	}
}

func TestRecovery_NoActiveGroup_NoTakeover(t *testing.T) {
	st, _, svc, rec := recoveryHarness(t)
	route := svc.AddRoute(domain.Route{Path: []domain.Coord{
		{Lat: 30.0, Lng: 100.000}, {Lat: 30.0, Lng: 100.010},
	}})
	victim := setupPatrolTask(svc, route, "termV", "S1", domain.Coord{Lat: 30.0, Lng: 100.001}, "v1")

	ev, err := rec.HandleDeviceDisconnect(victim.ID)
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if ev.Type != domain.RecoveryNoTakeover {
		t.Fatalf("expected no_takeover, got %s", ev.Type)
	}
	if len(st.Takeovers()) != 0 {
		t.Fatalf("expected no takeovers, got %d", len(st.Takeovers()))
	}
	// Chief notification is still raised so the interruption is reviewed.
	if len(st.Notifications()) != 1 {
		t.Fatalf("expected 1 notification, got %d", len(st.Notifications()))
	}
}

func TestRecovery_IdempotentSkipInterrupted(t *testing.T) {
	st, _, svc, rec := recoveryHarness(t)
	route := svc.AddRoute(domain.Route{Path: []domain.Coord{
		{Lat: 30.0, Lng: 100.000}, {Lat: 30.0, Lng: 100.010},
	}})
	victim := setupPatrolTask(svc, route, "termV", "S1", domain.Coord{Lat: 30.0, Lng: 100.001}, "v1")

	if _, err := rec.HandleDeviceDisconnect(victim.ID); err != nil {
		t.Fatalf("first recover: %v", err)
	}
	// Second call must not double-process the already-interrupted task.
	if _, err := rec.HandleDeviceDisconnect(victim.ID); err == nil {
		t.Fatal("recovering an interrupted task must error")
	}
	if len(st.RecoveryEvents()) != 1 {
		t.Fatalf("expected exactly 1 recovery event, got %d", len(st.RecoveryEvents()))
	}
}

// setupPatrolTask assigns a task and records one check-in at coord, leaving it
// in_progress with a known last positioning point.
func setupPatrolTask(svc *Service, route domain.Route, terminalID, station string, coord domain.Coord, ref string) domain.Task {
	tm := svc.RegisterTerminal(domain.Terminal{ID: domain.TerminalID(terminalID), RangerID: "R"})
	tk, err := svc.AssignTask(domain.Task{RouteID: route.ID, TerminalID: tm.ID, StationID: domain.StationID(station)})
	if err != nil {
		panic(err)
	}
	if _, _, err := svc.SubmitCheckIn(domain.CheckIn{
		TaskID: tk.ID, ClientRef: ref, Coord: coord, At: svc.Clock().Now(),
	}); err != nil {
		panic(err)
	}
	return tk
}

func TestRecovery_ScanAndRecover_StaleTriggersTakeover(t *testing.T) {
	st, clk, svc, rec := recoveryHarness(t) // staleFor = 5m
	route := svc.AddRoute(domain.Route{Path: []domain.Coord{
		{Lat: 30.0, Lng: 100.000}, {Lat: 30.0, Lng: 100.010}, {Lat: 30.0, Lng: 100.020},
	}})
	victim := setupPatrolTask(svc, route, "termV", "S1", domain.Coord{Lat: 30.0, Lng: 100.001}, "v1")
	neighbour := setupPatrolTask(svc, route, "termN", "S2", domain.Coord{Lat: 30.0, Lng: 100.011}, "n1")

	// Simulate time passing; only the victim goes silent while the neighbour
	// keeps heartbeating, so it stays a valid takeover candidate.
	clk.advance(6 * time.Minute)
	_ = svc.Heartbeat("termN")

	handled, err := rec.ScanAndRecover(context.Background())
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if handled != 1 {
		t.Fatalf("expected 1 handled, got %d", handled)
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

func TestRecovery_ScanAndRecover_FreshNoOp(t *testing.T) {
	st, clk, svc, rec := recoveryHarness(t)
	route := svc.AddRoute(domain.Route{Path: []domain.Coord{
		{Lat: 30.0, Lng: 100.000}, {Lat: 30.0, Lng: 100.010},
	}})
	victim := setupPatrolTask(svc, route, "termV", "S1", domain.Coord{Lat: 30.0, Lng: 100.001}, "v1")

	// Only one minute passes: below the 5 minute staleness threshold.
	clk.advance(time.Minute)
	handled, err := rec.ScanAndRecover(context.Background())
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if handled != 0 {
		t.Fatalf("expected no recovery, got %d", handled)
	}
	v, _ := st.Task(victim.ID)
	if v.Status != domain.TaskInProgress {
		t.Fatalf("task should remain in_progress, got %s", v.Status)
	}
}
