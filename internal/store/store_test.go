package store

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ecopatrol/internal/domain"
)

func TestStore_AssignTask_ClosureRejectsNonAuthorized(t *testing.T) {
	s := New()
	now := time.UnixMilli(1_000_000)
	s.AddClosure(domain.ClosureWindow{Type: domain.ClosureSeason, StartAt: now, EndAt: now.Add(time.Hour)})

	// Non-authorized entry during closure is rejected.
	_, err := s.AssignTask(domain.Task{AssignedAt: now, Authorized: false})
	if err == nil {
		t.Fatal("non-authorized assignment during closure must be rejected")
	}
	// Authorized entry is allowed.
	tk, err := s.AssignTask(domain.Task{AssignedAt: now, Authorized: true, StationID: "S1"})
	if err != nil {
		t.Fatalf("authorized assignment should succeed: %v", err)
	}
	if tk.Status != domain.TaskPending {
		t.Fatalf("status=%s want pending", tk.Status)
	}
}

func TestStore_AllocationFirstSubmittedWins(t *testing.T) {
	s := New()
	base := time.UnixMilli(1_000_000)
	req := domain.Allocation{
		Type: domain.ResourceVehicle, ResourceID: "V1",
		StartAt: base, EndAt: base.Add(time.Hour),
	}

	const n = 32
	var confirmed, rejected int32
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		i := i
		go func() {
			defer wg.Done()
			a := req
			a.GroupID = itoa(i + 1)
			out, err := s.RequestAllocation(a)
			if err == nil && out.Status == domain.AllocConfirmed {
				atomic.AddInt32(&confirmed, 1)
			} else {
				atomic.AddInt32(&rejected, 1)
			}
		}()
	}
	wg.Wait()

	if confirmed != 1 {
		t.Fatalf("expected exactly 1 confirmed, got %d", confirmed)
	}
	if rejected != n-1 {
		t.Fatalf("expected %d rejected, got %d", n-1, rejected)
	}
	// The confirmed allocation is stored; the rest are rejected with reasons.
	allocs := s.Allocations()
	var gotConfirmed, gotRejected int
	for _, a := range allocs {
		switch a.Status {
		case domain.AllocConfirmed:
			gotConfirmed++
		case domain.AllocRejected:
			if a.RejectReason == "" {
				t.Fatal("rejected allocation must carry a reschedule reason")
			}
			gotRejected++
		}
	}
	if gotConfirmed != 1 || gotRejected != n-1 {
		t.Fatalf("storage mismatch: confirmed=%d rejected=%d", gotConfirmed, gotRejected)
	}
}

func TestStore_RequestAllocation_ClosureRejectsOverlap(t *testing.T) {
	s := New()
	base := time.UnixMilli(1_000_000)
	s.AddClosure(domain.ClosureWindow{Type: domain.ClosureSeason,
		StartAt: base.Add(15 * time.Minute), EndAt: base.Add(45 * time.Minute)})

	a := domain.Allocation{Type: domain.ResourceDrone, ResourceID: "D1", GroupID: "G1",
		StartAt: base, EndAt: base.Add(time.Hour), Authorized: false}
	out, err := s.RequestAllocation(a)
	if err == nil {
		t.Fatal("non-authorized allocation overlapping closure must be rejected")
	}
	if out.Status != domain.AllocRejected {
		t.Fatalf("status=%s want rejected", out.Status)
	}
	// Authorized allocation across the closure is allowed.
	out2, err := s.RequestAllocation(domain.Allocation{
		Type: domain.ResourceDrone, ResourceID: "D2", GroupID: "G2",
		StartAt: base, EndAt: base.Add(time.Hour), Authorized: true})
	if err != nil || out2.Status != domain.AllocConfirmed {
		t.Fatalf("authorized allocation should succeed: %v %s", err, out2.Status)
	}
}

func TestStore_SubmitCheckInIdempotentAndWarnings(t *testing.T) {
	s := New()
	route := s.AddRoute(domain.Route{Path: []domain.Coord{{Lat: 30, Lng: 100}, {Lat: 30, Lng: 100.01}}})
	task, _ := s.AssignTask(domain.Task{RouteID: route.ID, AssignedAt: time.UnixMilli(1_000_000)})

	ci := domain.CheckIn{ClientRef: "r1", TaskID: task.ID,
		Coord: domain.Coord{Lat: 30, Lng: 100.005}, At: time.UnixMilli(1_000_000)}
	added1, warns1, err := s.SubmitCheckIn(ci, domain.DefaultCheckInPolicy())
	if err != nil || !added1 || len(warns1) != 0 {
		t.Fatalf("first check-in: added=%v warns=%v err=%v", added1, warns1, err)
	}
	// Duplicate ClientRef is deduplicated.
	added2, _, _ := s.SubmitCheckIn(ci, domain.DefaultCheckInPolicy())
	if added2 {
		t.Fatal("duplicate check-in must not be added")
	}
	// Deviation check-in produces a warning.
	added3, warns3, err := s.SubmitCheckIn(domain.CheckIn{
		ClientRef: "r2", TaskID: task.ID, Coord: domain.Coord{Lat: 30.001, Lng: 100.005},
		At: time.UnixMilli(1_100_000)}, domain.DefaultCheckInPolicy())
	if err != nil || !added3 || len(warns3) != 1 || warns3[0].Type != domain.WarningDeviation {
		t.Fatalf("deviation check-in: added=%v warns=%v err=%v", added3, warns3, err)
	}
}

func TestStore_ReportIncidentDedup(t *testing.T) {
	s := New()
	inc := domain.Incident{Type: domain.IncidentFire, Coord: domain.Coord{Lat: 30, Lng: 100},
		At: time.UnixMilli(1_000_000), ClientRef: "fire-1",
		Photo: &domain.Photo{Data: []byte("png"), Coord: domain.Coord{Lat: 30, Lng: 100}, At: time.UnixMilli(1_000_000)}}

	created1, isNew, err := s.ReportIncident(inc)
	if err != nil || !isNew {
		t.Fatalf("first report: created=%v new=%v err=%v", created1.ID, isNew, err)
	}
	// Re-submitting the same ClientRef returns the existing record.
	created2, isNew2, err := s.ReportIncident(inc)
	if err != nil || isNew2 {
		t.Fatalf("duplicate report must be deduped: new=%v err=%v", isNew2, err)
	}
	if created1.ID != created2.ID {
		t.Fatalf("dedup returned different IDs: %s vs %s", created1.ID, created2.ID)
	}
	if len(s.Incidents()) != 1 {
		t.Fatalf("expected 1 incident, got %d", len(s.Incidents()))
	}
	// Invalid incident (fire without photo) errors.
	_, _, err = s.ReportIncident(domain.Incident{Type: domain.IncidentFire, At: time.Now()})
	if err == nil {
		t.Fatal("invalid incident must error")
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}
