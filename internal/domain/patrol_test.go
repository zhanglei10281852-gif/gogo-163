package domain

import (
	"testing"
	"time"
)

func TestHaversine_KnownDistance(t *testing.T) {
	a := Coord{Lat: 30.0, Lng: 100.0}
	b := Coord{Lat: 30.0, Lng: 100.01} // ~0.01 deg lng at lat 30
	d := Haversine(a, b)
	if d < 900 || d > 1000 {
		t.Fatalf("expected ~964m, got %.1f", d)
	}
}

func TestMinDistanceToPath_OnAndOff(t *testing.T) {
	path := []Coord{{Lat: 30.0, Lng: 100.0}, {Lat: 30.0, Lng: 100.01}}
	on := MinDistanceToPath(Coord{Lat: 30.0, Lng: 100.005}, path)
	if on > 5 {
		t.Fatalf("on-route point should be ~0m, got %.1f", on)
	}
	off := MinDistanceToPath(Coord{Lat: 30.001, Lng: 100.005}, path) // ~111m north
	if off < 80 {
		t.Fatalf("off-route point should be >80m, got %.1f", off)
	}
}

func TestAddCheckIn_StartsPendingAndIdempotent(t *testing.T) {
	task := &Task{ID: "t1", Status: TaskPending}
	route := Route{Path: []Coord{{Lat: 30.0, Lng: 100.0}, {Lat: 30.0, Lng: 100.01}}}
	ci := CheckIn{ClientRef: "r1", Coord: Coord{Lat: 30.0, Lng: 100.005}, At: time.UnixMilli(1_000_000)}

	added, warns, err := task.AddCheckIn(ci, route, DefaultCheckInPolicy())
	if err != nil || !added || len(warns) != 0 {
		t.Fatalf("first check-in: added=%v warns=%d err=%v", added, len(warns), err)
	}
	if task.Status != TaskInProgress {
		t.Fatalf("status=%s want in_progress", task.Status)
	}
	if len(task.CheckIns) != 1 {
		t.Fatalf("expected 1 check-in, got %d", len(task.CheckIns))
	}

	// Same ClientRef must be deduplicated.
	added2, _, _ := task.AddCheckIn(ci, route, DefaultCheckInPolicy())
	if added2 {
		t.Fatal("duplicate check-in must not be added")
	}
	if len(task.CheckIns) != 1 {
		t.Fatalf("dedup failed: %d check-ins", len(task.CheckIns))
	}
}

func TestAddCheckIn_IntervalViolationWarning(t *testing.T) {
	task := &Task{ID: "t1", Status: TaskPending}
	route := Route{Path: []Coord{{Lat: 30.0, Lng: 100.0}, {Lat: 30.0, Lng: 100.01}}}
	t0 := time.UnixMilli(1_000_000)
	_, _, _ = task.AddCheckIn(CheckIn{ClientRef: "a", Coord: Coord{Lat: 30.0, Lng: 100.0}, At: t0}, route, DefaultCheckInPolicy())

	// 20 minutes later exceeds the 15 minute max interval.
	_, warns, err := task.AddCheckIn(
		CheckIn{ClientRef: "b", Coord: Coord{Lat: 30.0, Lng: 100.005}, At: t0.Add(20 * time.Minute)},
		route, DefaultCheckInPolicy())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(warns) != 1 || warns[0].Type != WarningInterval {
		t.Fatalf("expected one interval warning, got %+v", warns)
	}
}

func TestAddCheckIn_DeviationWarning(t *testing.T) {
	task := &Task{ID: "t1", Status: TaskPending}
	route := Route{Path: []Coord{{Lat: 30.0, Lng: 100.0}, {Lat: 30.0, Lng: 100.01}}}
	t0 := time.UnixMilli(1_000_000)
	_, warns, err := task.AddCheckIn(
		CheckIn{ClientRef: "a", Coord: Coord{Lat: 30.001, Lng: 100.005}, At: t0}, // ~111m off route
		route, DefaultCheckInPolicy())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(warns) != 1 || warns[0].Type != WarningDeviation {
		t.Fatalf("expected one deviation warning, got %+v", warns)
	}
}

func TestTask_CompleteRejectsCheckIn(t *testing.T) {
	task := &Task{ID: "t1", Status: TaskInProgress}
	if err := task.Complete(time.Now()); err != nil {
		t.Fatalf("complete: %v", err)
	}
	if task.Status != TaskCompleted {
		t.Fatalf("status=%s want completed", task.Status)
	}
	_, _, err := task.AddCheckIn(CheckIn{ClientRef: "x", Coord: Coord{Lat: 1, Lng: 1}, At: time.Now()}, Route{}, DefaultCheckInPolicy())
	if err == nil {
		t.Fatal("check-in on completed task must error")
	}
}

func TestReport_SubmitAndReviewTransitions(t *testing.T) {
	r := &Report{ID: "r1", Status: ReportDraft}
	if err := r.Submit(time.UnixMilli(2_000_000)); err != nil {
		t.Fatalf("submit: %v", err)
	}
	if r.Status != ReportSubmitted {
		t.Fatalf("status=%s want submitted", r.Status)
	}
	if err := r.Review("chief-1", time.UnixMilli(3_000_000), false, "missing photos"); err != nil {
		t.Fatalf("review: %v", err)
	}
	if r.Status != ReportRejected || r.ReviewedBy != "chief-1" {
		t.Fatalf("unexpected review state: %+v", r)
	}
	// Re-reviewing must fail.
	if err := r.Review("chief-1", time.Now(), true, ""); err == nil {
		t.Fatal("re-review must fail")
	}
}
