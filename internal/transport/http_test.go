package transport

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"ecopatrol/internal/app"
	"ecopatrol/internal/domain"
	"ecopatrol/internal/store"
)

func newTestServer(t *testing.T) (http.Handler, *app.Service, *app.RecoveryService, *store.Store) {
	t.Helper()
	st := store.New()
	svc := app.New(st, app.WithSyncer(app.LocalBureauSyncer{}))
	rec := app.NewRecovery(st, app.RealClock(), time.Minute)
	return New(svc, rec).Handler(), svc, rec, st
}

func doJSON(t *testing.T, h http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		r = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func decodeBody(t *testing.T, rr *httptest.ResponseRecorder, v any) {
	t.Helper()
	if err := json.Unmarshal(rr.Body.Bytes(), v); err != nil {
		t.Fatalf("decode body %q: %v", rr.Body.String(), err)
	}
}

func rfc(t time.Time) string { return t.Format(time.RFC3339) }

func TestHTTP_Healthz(t *testing.T) {
	h, _, _, _ := newTestServer(t)
	rr := doJSON(t, h, "GET", "/healthz", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d want 200", rr.Code)
	}
	var body map[string]string
	decodeBody(t, rr, &body)
	if body["status"] != "ok" {
		t.Fatalf("body=%+v", body)
	}
}

func TestHTTP_AssignTaskAndCheckIn(t *testing.T) {
	h, _, _, _ := newTestServer(t)
	now := time.Now().Truncate(time.Second)

	// Register a route.
	rr := doJSON(t, h, "POST", "/api/routes", domain.Route{
		Path: []domain.Coord{{Lat: 30, Lng: 100}, {Lat: 30, Lng: 100.01}},
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("route status=%d body=%s", rr.Code, rr.Body.String())
	}
	var route domain.Route
	decodeBody(t, rr, &route)

	// Chief assigns a task.
	rr = doJSON(t, h, "POST", "/api/tasks", map[string]any{
		"route_id": route.ID, "station_id": "S1", "grid": "G1", "terminal_id": "T1",
		"assigned_at": rfc(now),
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("task status=%d body=%s", rr.Code, rr.Body.String())
	}
	var task domain.Task
	decodeBody(t, rr, &task)
	if task.Status != domain.TaskPending {
		t.Fatalf("status=%s want pending", task.Status)
	}

	// Ranger checks in on-route.
	rr = doJSON(t, h, "POST", "/api/tasks/"+string(task.ID)+"/checkins", map[string]any{
		"client_ref": "c1", "coord": map[string]float64{"lat": 30, "lng": 100.005},
		"at": rfc(now.Add(1 * time.Minute)),
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("checkin status=%d body=%s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Added    bool             `json:"added"`
		Warnings []domain.Warning `json:"warnings"`
	}
	decodeBody(t, rr, &resp)
	if !resp.Added || len(resp.Warnings) != 0 {
		t.Fatalf("checkin added=%v warnings=%d", resp.Added, len(resp.Warnings))
	}

	// Duplicate check-in is idempotent.
	rr = doJSON(t, h, "POST", "/api/tasks/"+string(task.ID)+"/checkins", map[string]any{
		"client_ref": "c1", "coord": map[string]float64{"lat": 30, "lng": 100.005},
		"at": rfc(now.Add(1 * time.Minute)),
	})
	decodeBody(t, rr, &resp)
	if resp.Added {
		t.Fatal("duplicate check-in should not be added")
	}

	// Task is now in_progress with one check-in.
	rr = doJSON(t, h, "GET", "/api/tasks/"+string(task.ID), nil)
	decodeBody(t, rr, &task)
	if task.Status != domain.TaskInProgress || len(task.CheckIns) != 1 {
		t.Fatalf("task state=%s checkins=%d", task.Status, len(task.CheckIns))
	}
}

func TestHTTP_AllocationConflict_409(t *testing.T) {
	h, _, _, _ := newTestServer(t)
	now := time.Now().Truncate(time.Second)
	body := map[string]any{
		"type": "vehicle", "resource_id": "V1",
		"start_at": rfc(now), "end_at": rfc(now.Add(time.Hour)),
	}

	rr := doJSON(t, h, "POST", "/api/allocations", withGroup(body, "G1"))
	if rr.Code != http.StatusCreated {
		t.Fatalf("first alloc status=%d body=%s", rr.Code, rr.Body.String())
	}

	rr = doJSON(t, h, "POST", "/api/allocations", withGroup(body, "G2"))
	if rr.Code != http.StatusConflict {
		t.Fatalf("conflict status=%d want 409 body=%s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Error      string            `json:"error"`
		Allocation domain.Allocation `json:"allocation"`
	}
	decodeBody(t, rr, &resp)
	if resp.Allocation.Status != domain.AllocRejected {
		t.Fatalf("allocation status=%s want rejected", resp.Allocation.Status)
	}
}

func TestHTTP_ClosureRejectsEntry_403(t *testing.T) {
	h, _, _, _ := newTestServer(t)
	now := time.Now().Truncate(time.Second)

	rr := doJSON(t, h, "POST", "/api/closures", map[string]any{
		"type": "closure_season", "start_at": rfc(now), "end_at": rfc(now.Add(time.Hour)),
		"authorized_only": true,
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("closure status=%d body=%s", rr.Code, rr.Body.String())
	}

	// Non-authorized task assignment during closure is forbidden.
	rr = doJSON(t, h, "POST", "/api/tasks", map[string]any{
		"route_id": "R1", "station_id": "S1", "assigned_at": rfc(now.Add(time.Minute)),
	})
	if rr.Code != http.StatusForbidden {
		t.Fatalf("entry status=%d want 403 body=%s", rr.Code, rr.Body.String())
	}

	// Authorized assignment is allowed.
	rr = doJSON(t, h, "POST", "/api/tasks", map[string]any{
		"route_id": "R1", "station_id": "S1", "authorized": true,
		"assigned_at": rfc(now.Add(time.Minute)),
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("authorized entry status=%d body=%s", rr.Code, rr.Body.String())
	}
}

func TestHTTP_IncidentDedup(t *testing.T) {
	h, _, _, _ := newTestServer(t)
	now := time.Now().Truncate(time.Second)
	body := map[string]any{
		"type": "fire", "coord": map[string]float64{"lat": 30, "lng": 100},
		"at": rfc(now), "client_ref": "fire-1",
		"photo": map[string]any{
			"data": []byte("png"), "coord": map[string]float64{"lat": 30, "lng": 100}, "at": rfc(now),
		},
	}

	rr := doJSON(t, h, "POST", "/api/incidents", body)
	if rr.Code != http.StatusCreated {
		t.Fatalf("first incident status=%d body=%s", rr.Code, rr.Body.String())
	}

	// Re-submitting the same ClientRef is deduplicated (200, not 201).
	rr = doJSON(t, h, "POST", "/api/incidents", body)
	if rr.Code != http.StatusOK {
		t.Fatalf("dup incident status=%d want 200 body=%s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Deduplicated bool `json:"deduplicated"`
	}
	decodeBody(t, rr, &resp)
	if !resp.Deduplicated {
		t.Fatal("expected deduplicated=true")
	}
}

func TestHTTP_RecoveryEndpoint(t *testing.T) {
	h, svc, rec, st := newTestServer(t)

	// Initially empty.
	rr := doJSON(t, h, "GET", "/api/recovery", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("recovery status=%d", rr.Code)
	}
	var resp struct {
		Events []domain.RecoveryEvent `json:"events"`
	}
	decodeBody(t, rr, &resp)
	if len(resp.Events) != 0 {
		t.Fatalf("expected no events, got %d", len(resp.Events))
	}

	// Trigger a recovery and observe it via the API.
	route := svc.AddRoute(domain.Route{Path: []domain.Coord{{Lat: 30, Lng: 100}, {Lat: 30, Lng: 100.01}}})
	tm := svc.RegisterTerminal(domain.Terminal{ID: "T1", RangerID: "R"})
	tk, _ := svc.AssignTask(domain.Task{RouteID: route.ID, TerminalID: tm.ID, StationID: "S1"})
	_, _, _ = svc.SubmitCheckIn(domain.CheckIn{TaskID: tk.ID, ClientRef: "c1", Coord: domain.Coord{Lat: 30, Lng: 100.005}, At: time.Now()})
	if _, err := rec.HandleDeviceDisconnect(tk.ID); err != nil {
		t.Fatalf("recover: %v", err)
	}

	rr = doJSON(t, h, "GET", "/api/recovery", nil)
	decodeBody(t, rr, &resp)
	if len(resp.Events) != 1 || resp.Events[0].Type != domain.RecoveryNoTakeover {
		t.Fatalf("expected one no_takeover event, got %+v", resp.Events)
	}
	if len(st.Notifications()) != 1 {
		t.Fatalf("expected chief notification, got %d", len(st.Notifications()))
	}
}

func withGroup(m map[string]any, group string) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}
	out["group_id"] = group
	return out
}
