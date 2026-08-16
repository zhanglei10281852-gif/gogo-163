package transport

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"ecopatrol/internal/domain"
)

// TestReportIncidentRejectsAnInvalidReport covers what the incident endpoint
// answers when a report does not pass the reporting rules. A ranger reporting a
// fire has to be told at once that the photo is missing, because the report is
// the only thing that starts the bureau sync clock: an answer that reads like an
// acceptance means the fire is never escalated and nobody finds out until the
// smoke does the telling.
func TestReportIncidentRejectsAnInvalidReport(t *testing.T) {
	h, _, _, _ := newTestServer(t)
	now := time.Now().Truncate(time.Second)
	here := map[string]float64{"lat": 30, "lng": 100}

	rr := doJSON(t, h, "POST", "/api/incidents", map[string]any{
		"type": "fire", "coord": here, "at": rfc(now),
	})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("a fire report with no photo answered %d: %s", rr.Code, rr.Body.String())
	}
	var refusal map[string]string
	decodeBody(t, rr, &refusal)
	if !strings.Contains(refusal["error"], "photo") {
		t.Fatalf("the refusal reads %q", rr.Body.String())
	}

	// Every other malformed report is refused too.
	for _, body := range []map[string]any{
		{"coord": here, "at": rfc(now)},
		{"type": "fire", "coord": here},
		{"type": "fire", "at": rfc(now),
			"photo": map[string]any{"data": []byte("png"), "coord": here, "at": rfc(now)}},
		{"type": "fire", "coord": here, "at": rfc(now),
			"photo": map[string]any{"data": []byte("png"), "coord": here}},
		{"type": "pest", "at": rfc(now)},
	} {
		rr = doJSON(t, h, "POST", "/api/incidents", body)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("%v answered %d: %s", body, rr.Code, rr.Body.String())
		}
	}

	// Nothing that was refused was written down.
	rr = doJSON(t, h, "GET", "/api/incidents", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("list answered %d", rr.Code)
	}
	var listed []domain.Incident
	decodeBody(t, rr, &listed)
	if len(listed) != 0 {
		t.Fatalf("a refused report was written down: %+v", listed)
	}

	// A complete report is accepted, and only then does it appear.
	valid := map[string]any{
		"type": "fire", "coord": here, "at": rfc(now), "client_ref": "fire-1",
		"photo": map[string]any{"data": []byte("png"), "coord": here, "at": rfc(now)},
	}
	rr = doJSON(t, h, "POST", "/api/incidents", valid)
	if rr.Code != http.StatusCreated {
		t.Fatalf("a complete fire report answered %d: %s", rr.Code, rr.Body.String())
	}
	var stored domain.Incident
	decodeBody(t, rr, &stored)
	if stored.ID == "" || stored.Status != domain.IncidentReported {
		t.Fatalf("the stored report is %+v", stored)
	}
	rr = doJSON(t, h, "GET", "/api/incidents", nil)
	decodeBody(t, rr, &listed)
	if len(listed) != 1 || listed[0].ID != stored.ID {
		t.Fatalf("the list reads %+v", listed)
	}

	// Sending the same report again is a de-duplication, which is a different
	// answer from a refusal and from a fresh acceptance.
	rr = doJSON(t, h, "POST", "/api/incidents", valid)
	if rr.Code != http.StatusOK {
		t.Fatalf("a retransmitted report answered %d: %s", rr.Code, rr.Body.String())
	}
	var dedup struct {
		Incident     domain.Incident `json:"incident"`
		Deduplicated bool            `json:"deduplicated"`
	}
	decodeBody(t, rr, &dedup)
	if !dedup.Deduplicated || dedup.Incident.ID != stored.ID {
		t.Fatalf("the retransmission answered %s", rr.Body.String())
	}
	rr = doJSON(t, h, "GET", "/api/incidents", nil)
	decodeBody(t, rr, &listed)
	if len(listed) != 1 {
		t.Fatalf("the retransmission stored a second copy: %+v", listed)
	}
}
