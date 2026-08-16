package app

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"ecopatrol/internal/domain"
	"ecopatrol/internal/store"
)

type fakeClock struct{ now time.Time }

func (f *fakeClock) Now() time.Time          { return f.now }
func (f *fakeClock) advance(d time.Duration) { f.now = f.now.Add(d) }

// flakySyncer fails the first failUntil Sync calls then succeeds, recording
// every call so tests can assert retry/overdue behaviour.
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
func (f *flakySyncer) callCount() int { f.mu.Lock(); defer f.mu.Unlock(); return f.calls }

func newTestService(t *testing.T, clk *fakeClock, syncer BureauSyncer) *Service {
	t.Helper()
	st := store.New()
	return New(st, WithClock(clk), WithSyncer(syncer), WithSLA(2*time.Minute))
}

func TestService_SubmitCheckIn_LiveAndOfflineDedup(t *testing.T) {
	clk := &fakeClock{now: time.UnixMilli(1_000_000)}
	svc := newTestService(t, clk, LocalBureauSyncer{})
	route := svc.AddRoute(domain.Route{Path: []domain.Coord{{Lat: 30, Lng: 100}, {Lat: 30, Lng: 100.01}}})
	tm := svc.RegisterTerminal(domain.Terminal{ID: "term1", RangerID: "R1"})
	tk, err := svc.AssignTask(domain.Task{RouteID: route.ID, RangerID: "R1", TerminalID: tm.ID})
	if err != nil {
		t.Fatalf("assign: %v", err)
	}

	// Live check-in arrives immediately.
	added, _, err := svc.SubmitCheckIn(domain.CheckIn{
		TaskID: tk.ID, ClientRef: "a", Coord: domain.Coord{Lat: 30, Lng: 100.005}, At: clk.Now()})
	if err != nil || !added {
		t.Fatalf("live check-in: added=%v err=%v", added, err)
	}

	// Terminal was offline and buffered three items, one duplicating the live
	// check-in. Flushing must add only the two new ones (timestamp dedup).
	batch := []domain.CheckIn{
		{ClientRef: "a", Coord: domain.Coord{Lat: 30, Lng: 100.005}, At: clk.Now()},                       // dup
		{ClientRef: "b", Coord: domain.Coord{Lat: 30, Lng: 100.006}, At: clk.Now().Add(5 * time.Minute)},  // new
		{ClientRef: "c", Coord: domain.Coord{Lat: 30, Lng: 100.007}, At: clk.Now().Add(10 * time.Minute)}, // new
	}
	stored := svc.SubmitBatchCheckIns(tk.ID, batch)
	if stored != 2 {
		t.Fatalf("batch retransmit should store 2, got %d", stored)
	}
	updated, _ := svc.Task(tk.ID)
	if len(updated.CheckIns) != 3 {
		t.Fatalf("expected 3 total check-ins, got %d", len(updated.CheckIns))
	}
	// The terminal heartbeat was refreshed to the latest check-in time.
	term, _ := svc.Store().Terminal(tm.ID)
	if !term.LastSeenAt.Equal(batch[2].At) {
		t.Fatalf("terminal LastSeenAt=%v want %v", term.LastSeenAt, batch[2].At)
	}
}

func TestService_RequestAllocation_RescheduleOnConflict(t *testing.T) {
	clk := &fakeClock{now: time.UnixMilli(1_000_000)}
	svc := newTestService(t, clk, LocalBureauSyncer{})
	base := clk.Now()
	req := domain.Allocation{Type: domain.ResourceVehicle, ResourceID: "V1",
		StartAt: base, EndAt: base.Add(time.Hour)}

	first, err := svc.RequestAllocation(setGroup(req, "G1"))
	if err != nil || first.Status != domain.AllocConfirmed {
		t.Fatalf("first should be confirmed: %v %s", err, first.Status)
	}
	second, err := svc.RequestAllocation(setGroup(req, "G2"))
	if err == nil {
		t.Fatal("conflicting second allocation must error")
	}
	if second.Status != domain.AllocRejected || second.RejectReason == "" {
		t.Fatalf("second should be rejected with reason, got %+v", second)
	}
	// The prompt must advise rescheduling.
	if !contains(second.RejectReason, "reschedule") {
		t.Fatalf("reason should prompt reschedule: %q", second.RejectReason)
	}
}

func TestService_ReportIncident_Validation(t *testing.T) {
	clk := &fakeClock{now: time.UnixMilli(1_000_000)}
	svc := newTestService(t, clk, LocalBureauSyncer{})

	// Fire without a photo is rejected.
	_, _, err := svc.ReportIncident(domain.Incident{Type: domain.IncidentFire, Coord: domain.Coord{Lat: 30, Lng: 100}})
	if err == nil {
		t.Fatal("fire without photo must be rejected")
	}
	// Fire with a geotagged photo is accepted and flagged for sync.
	out, created, err := svc.ReportIncident(domain.Incident{
		Type: domain.IncidentFire, Coord: domain.Coord{Lat: 30, Lng: 100}, At: clk.Now(),
		ClientRef: "f1",
		Photo:     &domain.Photo{Data: []byte("png"), Coord: domain.Coord{Lat: 30, Lng: 100}, At: clk.Now()},
	})
	if err != nil || !created {
		t.Fatalf("valid fire report: created=%v err=%v", created, err)
	}
	if out.Status != domain.IncidentReported {
		t.Fatalf("status=%s want reported", out.Status)
	}
	// Re-reporting the same ClientRef deduplicates.
	_, created2, _ := svc.ReportIncident(domain.Incident{
		Type: domain.IncidentFire, Coord: domain.Coord{Lat: 30, Lng: 100}, At: clk.Now(),
		ClientRef: "f1",
		Photo:     &domain.Photo{Data: []byte("png"), Coord: domain.Coord{Lat: 30, Lng: 100}, At: clk.Now()},
	})
	if created2 {
		t.Fatal("duplicate incident must be deduplicated")
	}
}

func TestService_SyncIncidents_RetryThenSucceed(t *testing.T) {
	clk := &fakeClock{now: time.UnixMilli(1_000_000)}
	syncer := &flakySyncer{failUntil: 2}
	svc := newTestService(t, clk, syncer)

	inc, _, _ := svc.ReportIncident(domain.Incident{
		Type: domain.IncidentFire, Coord: domain.Coord{Lat: 30, Lng: 100}, At: clk.Now(),
		Photo: &domain.Photo{Data: []byte("png"), Coord: domain.Coord{Lat: 30, Lng: 100}, At: clk.Now()},
	})

	// Two failed sync attempts.
	r1 := svc.SyncIncidents(context.Background())
	if r1.Synced != 0 || r1.Failed != 1 {
		t.Fatalf("attempt 1: %+v", r1)
	}
	r2 := svc.SyncIncidents(context.Background())
	if r2.Synced != 0 || r2.Failed != 1 {
		t.Fatalf("attempt 2: %+v", r2)
	}
	// Third attempt succeeds -> recovered.
	r3 := svc.SyncIncidents(context.Background())
	if r3.Synced != 1 || r3.Failed != 0 {
		t.Fatalf("attempt 3 should recover: %+v", r3)
	}
	got, _ := svc.Store().Incident(inc.ID)
	if got.Status != domain.IncidentSynced || got.SyncAttempts != 2 {
		t.Fatalf("recovery mismatch: status=%s attempts=%d", got.Status, got.SyncAttempts)
	}
	if !got.SyncedAt.IsZero() && got.SyncedAt.Before(got.ReportedAt) {
		t.Fatal("SyncedAt should not be before ReportedAt")
	}
}

func TestService_SyncIncidents_OverdueAlert(t *testing.T) {
	clk := &fakeClock{now: time.UnixMilli(1_000_000)}
	syncer := &flakySyncer{failUntil: 100} // always fails
	svc := newTestService(t, clk, syncer)

	inc, _, _ := svc.ReportIncident(domain.Incident{
		Type: domain.IncidentFire, Coord: domain.Coord{Lat: 30, Lng: 100}, At: clk.Now(),
		Photo: &domain.Photo{Data: []byte("png"), Coord: domain.Coord{Lat: 30, Lng: 100}, At: clk.Now()},
	})

	// Within SLA: failed but not yet overdue.
	svc.SyncIncidents(context.Background())
	got, _ := svc.Store().Incident(inc.ID)
	if got.Overdue {
		t.Fatal("incident within SLA should not be overdue")
	}
	// Cross the 2-minute SLA: now flagged overdue.
	clk.advance(3 * time.Minute)
	svc.SyncIncidents(context.Background())
	got, _ = svc.Store().Incident(inc.ID)
	if !got.Overdue {
		t.Fatal("incident past SLA should be flagged overdue")
	}
	if got.Status != domain.IncidentReported {
		t.Fatalf("status=%s want reported (still pending sync)", got.Status)
	}
}

func setGroup(a domain.Allocation, group string) domain.Allocation {
	a.GroupID = group
	return a
}

func contains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
