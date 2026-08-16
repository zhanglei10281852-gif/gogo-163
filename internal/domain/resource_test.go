package domain

import (
	"testing"
	"time"
)

func TestAllocation_ConflictsDetectsOverlap(t *testing.T) {
	base := time.UnixMilli(1_000_000)
	a := Allocation{Type: ResourceVehicle, ResourceID: "V1", GroupID: "G1",
		StartAt: base, EndAt: base.Add(time.Hour), Status: AllocConfirmed}
	tests := []struct {
		name  string
		other Allocation
		want  bool
	}{
		{"overlap same resource", Allocation{Type: ResourceVehicle, ResourceID: "V1", GroupID: "G2",
			StartAt: base.Add(30 * time.Minute), EndAt: base.Add(90 * time.Minute), Status: AllocConfirmed}, true},
		{"different resource", Allocation{Type: ResourceVehicle, ResourceID: "V2", GroupID: "G2",
			StartAt: base, EndAt: base.Add(time.Hour), Status: AllocConfirmed}, false},
		{"different type", Allocation{Type: ResourceDrone, ResourceID: "V1", GroupID: "G2",
			StartAt: base, EndAt: base.Add(time.Hour), Status: AllocConfirmed}, false},
		{"non-overlapping", Allocation{Type: ResourceVehicle, ResourceID: "V1", GroupID: "G2",
			StartAt: base.Add(time.Hour), EndAt: base.Add(2 * time.Hour), Status: AllocConfirmed}, false},
		{"released does not conflict", Allocation{Type: ResourceVehicle, ResourceID: "V1", GroupID: "G2",
			StartAt: base, EndAt: base.Add(time.Hour), Status: AllocReleased}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := a.Conflicts(tc.other); got != tc.want {
				t.Fatalf("Conflicts=%v want %v", got, tc.want)
			}
		})
	}
}

func TestAllocation_ValidateAndStateTransitions(t *testing.T) {
	a := Allocation{Type: ResourceDrone, ResourceID: "D1", GroupID: "G1",
		StartAt: time.Now(), EndAt: time.Now().Add(time.Hour)}
	if err := a.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	a.Confirm(time.Now())
	if a.Status != AllocConfirmed {
		t.Fatalf("status=%s want confirmed", a.Status)
	}
	if err := a.Release(time.Now()); err != nil {
		t.Fatalf("release: %v", err)
	}
	if a.Status != AllocReleased {
		t.Fatalf("status=%s want released", a.Status)
	}
	// Releasing again must fail.
	if err := a.Release(time.Now()); err == nil {
		t.Fatal("double release must fail")
	}
	// Bad range must fail validation (start == end).
	at := time.Now()
	bad := Allocation{Type: ResourceVehicle, ResourceID: "V1", GroupID: "G1",
		StartAt: at, EndAt: at}
	if err := bad.Validate(); err == nil {
		t.Fatal("zero-duration allocation must fail validation")
	}
}

func TestClosureWindow_ActiveAndOverlap(t *testing.T) {
	cw := ClosureWindow{Type: ClosureSeason, StartAt: time.UnixMilli(1_000_000),
		EndAt: time.UnixMilli(2_000_000)}
	if !cw.Active(time.UnixMilli(1_500_000)) {
		t.Fatal("mid-window should be active")
	}
	if cw.Active(time.UnixMilli(2_000_000)) {
		t.Fatal("end boundary should not be active")
	}
	list := []ClosureWindow{cw}
	if _, ok := ActiveClosure(time.UnixMilli(1_500_000), list); !ok {
		t.Fatal("expected active closure")
	}
	if _, ok := ActiveClosure(time.UnixMilli(3_000_000), list); ok {
		t.Fatal("no closure expected outside window")
	}
	if _, ok := AnyClosureOverlap(time.UnixMilli(1_800_000), time.UnixMilli(2_200_000), list); !ok {
		t.Fatal("expected overlap")
	}
}

func TestTerminal_StaleDetection(t *testing.T) {
	now := time.UnixMilli(10_000_000)
	tm := Terminal{ID: "term1", Status: TerminalOnline, LastSeenAt: now.Add(-6 * time.Minute)}
	if !tm.Stale(now, 5*time.Minute) {
		t.Fatal("6-minute-old heartbeat should be stale")
	}
	if tm.Stale(now, 10*time.Minute) {
		t.Fatal("6-minute-old heartbeat should not be stale at 10m threshold")
	}
	empty := Terminal{ID: "term2"}
	if !empty.Stale(now, 5*time.Minute) {
		t.Fatal("never-seen terminal should be stale")
	}
	if !tm.MarkOffline() {
		t.Fatal("first MarkOffline should report transition")
	}
	if tm.MarkOffline() {
		t.Fatal("second MarkOffline should not report transition")
	}
}
