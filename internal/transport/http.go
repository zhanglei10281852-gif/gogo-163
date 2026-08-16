// Package transport exposes the ecopatrol application service over HTTP using
// only the standard library. Routes use Go 1.22+ method-and-path patterns so
// path parameters and verbs are matched declaratively.
package transport

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"ecopatrol/internal/app"
	"ecopatrol/internal/domain"
)

// Server wires the application service and recovery service to an HTTP mux.
type Server struct {
	svc      *app.Service
	recovery *app.RecoveryService
}

// New constructs a Server.
func New(svc *app.Service, recovery *app.RecoveryService) *Server {
	return &Server{svc: svc, recovery: recovery}
}

// Handler returns the configured http.Handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)

	mux.HandleFunc("POST /api/routes", s.addRoute)
	mux.HandleFunc("GET /api/routes/{id}", s.getRoute)

	mux.HandleFunc("POST /api/tasks", s.assignTask)
	mux.HandleFunc("GET /api/tasks", s.listTasks)
	mux.HandleFunc("GET /api/tasks/{id}", s.getTask)
	mux.HandleFunc("POST /api/tasks/{id}/checkins", s.checkIn)
	mux.HandleFunc("POST /api/tasks/{id}/checkins:batch", s.batchCheckIn)
	mux.HandleFunc("POST /api/tasks/{id}/complete", s.completeTask)

	mux.HandleFunc("POST /api/tasks/{id}/reports", s.submitReport)
	mux.HandleFunc("POST /api/reports/{id}/review", s.reviewReport)

	mux.HandleFunc("POST /api/incidents", s.reportIncident)
	mux.HandleFunc("GET /api/incidents", s.listIncidents)
	mux.HandleFunc("POST /api/incidents/{id}/ack", s.ackIncident)

	mux.HandleFunc("POST /api/allocations", s.requestAllocation)
	mux.HandleFunc("POST /api/allocations/{id}/release", s.releaseAllocation)

	mux.HandleFunc("POST /api/closures", s.addClosure)

	mux.HandleFunc("POST /api/terminals", s.registerTerminal)
	mux.HandleFunc("POST /api/terminals/{id}/heartbeat", s.heartbeat)

	mux.HandleFunc("GET /api/recovery", s.listRecovery)
	return logging(mux)
}

// ---- helpers --------------------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func decode[T any](r *http.Request) (T, error) {
	var v T
	if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
		return v, err
	}
	return v, nil
}

func parseTime(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, s)
	return t, err == nil
}

// logging is a minimal access log middleware.
func logging(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		h.ServeHTTP(w, r)
		log.Printf("%s %s %s", r.Method, r.URL.Path, time.Since(start))
	})
}

// ---- health ---------------------------------------------------------------

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// ---- routes ---------------------------------------------------------------

func (s *Server) addRoute(w http.ResponseWriter, r *http.Request) {
	rt, err := decode[domain.Route](r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid route: "+err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, s.svc.AddRoute(rt))
}

func (s *Server) getRoute(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.svc.Store().Route(domain.RouteID(r.PathValue("id")))
	if !ok {
		writeError(w, http.StatusNotFound, "route not found")
		return
	}
	writeJSON(w, http.StatusOK, rt)
}

// ---- tasks ----------------------------------------------------------------

type assignTaskReq struct {
	RouteID    domain.RouteID    `json:"route_id"`
	RangerID   domain.RangerID   `json:"ranger_id"`
	StationID  domain.StationID  `json:"station_id"`
	Grid       string            `json:"grid"`
	VehicleID  string            `json:"vehicle_id"`
	TerminalID domain.TerminalID `json:"terminal_id"`
	Authorized bool              `json:"authorized"`
	AssignedAt string            `json:"assigned_at"`
}

func (s *Server) assignTask(w http.ResponseWriter, r *http.Request) {
	req, err := decode[assignTaskReq](r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid task: "+err.Error())
		return
	}
	t := domain.Task{
		RouteID: req.RouteID, RangerID: req.RangerID, StationID: req.StationID,
		Grid: req.Grid, VehicleID: req.VehicleID, TerminalID: req.TerminalID,
		Authorized: req.Authorized,
	}
	if at, ok := parseTime(req.AssignedAt); ok {
		t.AssignedAt = at
	}
	out, err := s.svc.AssignTask(t)
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "closure") {
			status = http.StatusForbidden
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) listTasks(w http.ResponseWriter, r *http.Request) {
	if st := domain.TaskStatus(r.URL.Query().Get("status")); st != "" {
		writeJSON(w, http.StatusOK, s.svc.Store().TasksByStatus(st))
		return
	}
	writeJSON(w, http.StatusOK, s.svc.Tasks())
}

func (s *Server) getTask(w http.ResponseWriter, r *http.Request) {
	t, ok := s.svc.Task(domain.TaskID(r.PathValue("id")))
	if !ok {
		writeError(w, http.StatusNotFound, "task not found")
		return
	}
	writeJSON(w, http.StatusOK, t)
}

type checkInReq struct {
	ClientRef string        `json:"client_ref"`
	Coord     domain.Coord  `json:"coord"`
	At        string        `json:"at"`
	Photo     *domain.Photo `json:"photo"`
}

func (s *Server) checkIn(w http.ResponseWriter, r *http.Request) {
	req, err := decode[checkInReq](r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid check-in: "+err.Error())
		return
	}
	ci := domain.CheckIn{
		ClientRef: req.ClientRef,
		Coord:     req.Coord,
		Photo:     req.Photo,
		TaskID:    domain.TaskID(r.PathValue("id")),
	}
	if at, ok := parseTime(req.At); ok {
		ci.At = at
	}
	added, warnings, err := s.svc.SubmitCheckIn(ci)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"added":    added,
		"warnings": warnings,
	})
}

func (s *Server) batchCheckIn(w http.ResponseWriter, r *http.Request) {
	items, err := decode[[]checkInReq](r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid batch: "+err.Error())
		return
	}
	cis := make([]domain.CheckIn, 0, len(items))
	for _, it := range items {
		ci := domain.CheckIn{
			ClientRef: it.ClientRef, Coord: it.Coord, Photo: it.Photo,
			TaskID: domain.TaskID(r.PathValue("id")),
		}
		if at, ok := parseTime(it.At); ok {
			ci.At = at
		}
		cis = append(cis, ci)
	}
	n := s.svc.SubmitBatchCheckIns(domain.TaskID(r.PathValue("id")), cis)
	writeJSON(w, http.StatusOK, map[string]int{"stored": n})
}

func (s *Server) completeTask(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.CompleteTask(domain.TaskID(r.PathValue("id"))); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "completed"})
}

// ---- reports --------------------------------------------------------------

func (s *Server) submitReport(w http.ResponseWriter, r *http.Request) {
	rep, err := decode[domain.Report](r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid report: "+err.Error())
		return
	}
	rep.TaskID = domain.TaskID(r.PathValue("id"))
	writeJSON(w, http.StatusCreated, s.svc.SubmitReport(rep))
}

type reviewReq struct {
	Approved bool             `json:"approved"`
	Note     string           `json:"note"`
	Chief    domain.StationID `json:"chief"`
}

func (s *Server) reviewReport(w http.ResponseWriter, r *http.Request) {
	req, err := decode[reviewReq](r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid review: "+err.Error())
		return
	}
	if err := s.svc.ReviewReport(domain.ReportID(r.PathValue("id")), req.Chief, req.Approved, req.Note); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "reviewed"})
}

// ---- incidents ------------------------------------------------------------

func (s *Server) reportIncident(w http.ResponseWriter, r *http.Request) {
	inc, err := decode[domain.Incident](r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid incident: "+err.Error())
		return
	}
	out, created, err := s.svc.ReportIncident(inc)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !created {
		writeJSON(w, http.StatusOK, map[string]any{"incident": out, "deduplicated": true})
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) listIncidents(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.svc.Incidents())
}

func (s *Server) ackIncident(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.AcknowledgeIncident(domain.IncidentID(r.PathValue("id")), "bureau"); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "acknowledged"})
}

// ---- allocations ----------------------------------------------------------

func (s *Server) requestAllocation(w http.ResponseWriter, r *http.Request) {
	a, err := decode[domain.Allocation](r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid allocation: "+err.Error())
		return
	}
	out, err := s.svc.RequestAllocation(a)
	if err != nil {
		// Conflict / closure rejection: return the rejected allocation so the
		// caller sees the reschedule prompt.
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "allocation": out})
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) releaseAllocation(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.ReleaseAllocation(domain.AllocID(r.PathValue("id"))); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "released"})
}

// ---- closures -------------------------------------------------------------

func (s *Server) addClosure(w http.ResponseWriter, r *http.Request) {
	c, err := decode[domain.ClosureWindow](r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid closure: "+err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, s.svc.AddClosure(c))
}

// ---- terminals ------------------------------------------------------------

func (s *Server) registerTerminal(w http.ResponseWriter, r *http.Request) {
	tm, err := decode[domain.Terminal](r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid terminal: "+err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, s.svc.RegisterTerminal(tm))
}

func (s *Server) heartbeat(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.Heartbeat(domain.TerminalID(r.PathValue("id"))); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "online"})
}

// ---- recovery -------------------------------------------------------------

func (s *Server) listRecovery(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"events":        s.svc.RecoveryEvents(),
		"takeovers":     s.svc.Takeovers(),
		"notifications": s.svc.Notifications(),
	})
}

// ErrNotFound is exported for callers that map store results to HTTP status.
var ErrNotFound = errors.New("not found")
