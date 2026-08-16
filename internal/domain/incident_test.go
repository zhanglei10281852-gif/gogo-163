package domain

import (
	"testing"
	"time"
)

func TestIncident_FireRequiresPhoto(t *testing.T) {
	base := time.UnixMilli(1_000_000)
	// Fire without photo must fail.
	fire := Incident{Type: IncidentFire, Coord: Coord{Lat: 30, Lng: 100}, At: base}
	if err := fire.Validate(); err == nil {
		t.Fatal("fire incident without photo must fail validation")
	}
	// Fire with full photo passes.
	fire.Photo = &Photo{Data: []byte("png"), Coord: Coord{Lat: 30, Lng: 100}, At: base}
	if err := fire.Validate(); err != nil {
		t.Fatalf("valid fire incident: %v", err)
	}
	// Photo without timestamp fails.
	fire.Photo = &Photo{Data: []byte("png"), Coord: Coord{Lat: 30, Lng: 100}}
	if err := fire.Validate(); err == nil {
		t.Fatal("fire photo without timestamp must fail")
	}
	// Non-fire incident does not require a photo.
	pest := Incident{Type: IncidentPest, Coord: Coord{Lat: 30, Lng: 100}, At: base}
	if err := pest.Validate(); err != nil {
		t.Fatalf("pest incident should be valid: %v", err)
	}
}

func TestIncident_StateTransitions(t *testing.T) {
	inc := &Incident{Type: IncidentPoaching, Status: IncidentReported,
		ReportedAt: time.UnixMilli(1_000_000)}
	if err := inc.Acknowledge("bureau", time.Now()); err == nil {
		t.Fatal("acknowledging a non-synced incident must fail")
	}
	inc.MarkSynced(time.UnixMilli(1_100_000))
	if inc.Status != IncidentSynced {
		t.Fatalf("status=%s want synced", inc.Status)
	}
	if err := inc.Acknowledge("bureau", time.UnixMilli(1_200_000)); err != nil {
		t.Fatalf("acknowledge: %v", err)
	}
	if inc.Status != IncidentAcknowledged || inc.AcknowledgedBy != "bureau" {
		t.Fatalf("unexpected state: %+v", inc)
	}
}

func TestIncident_OverdueAndDedup(t *testing.T) {
	reported := time.UnixMilli(1_000_000)
	inc := Incident{Type: IncidentFire, Status: IncidentReported, ReportedAt: reported}
	if !inc.IsOverdue(reported.Add(3*time.Minute), 2*time.Minute) {
		t.Fatal("incident 3m old with 2m SLA should be overdue")
	}
	if inc.IsOverdue(reported.Add(1*time.Minute), 2*time.Minute) {
		t.Fatal("incident 1m old with 2m SLA should not be overdue")
	}
	// Synced incidents are never overdue.
	inc.MarkSynced(reported.Add(2 * time.Minute))
	if inc.IsOverdue(reported.Add(10*time.Minute), 2*time.Minute) {
		t.Fatal("synced incident should not be overdue")
	}
	// Dedup by ClientRef.
	a := Incident{ClientRef: "ref-1"}
	b := Incident{ClientRef: "ref-1"}
	c := Incident{ClientRef: "ref-2"}
	if !a.DuplicateOf(b) {
		t.Fatal("same ClientRef must be duplicates")
	}
	if a.DuplicateOf(c) {
		t.Fatal("different ClientRef must not be duplicates")
	}
}
