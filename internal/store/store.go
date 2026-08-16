// Package store provides a thread-safe, in-memory persistence layer for the
// ecopatrol domain. It is the single concurrency boundary: every business
// invariant that must hold atomically (resource double-booking, offline dedup,
// closure enforcement) is committed here under one lock, while the pure rule
// logic lives in package domain.
package store

import (
	"fmt"
	"sort"
	"sync"
	"time"

	"ecopatrol/internal/domain"
)

// Store is a concurrency-safe repository for all aggregates. It intentionally
// keeps no external dependencies so the whole service is self-contained and
// trivially testable without a database.
type Store struct {
	mu            sync.Mutex
	seq           uint64
	routes        map[domain.RouteID]domain.Route
	tasks         map[domain.TaskID]domain.Task
	reports       map[domain.ReportID]domain.Report
	incidents     map[domain.IncidentID]domain.Incident
	allocs        []domain.Allocation
	closures      []domain.ClosureWindow
	terminals     map[domain.TerminalID]domain.Terminal
	takeovers     []Takeover
	events        []domain.RecoveryEvent
	notifications []domain.ChiefNotification
}

// Takeover links an interrupted task to the neighbouring task that assumes its
// remaining route segments.
type Takeover struct {
	ID        string         `json:"id"`
	FromTask  domain.TaskID  `json:"from_task"`
	ToTask    domain.TaskID  `json:"to_task"`
	Segments  []domain.Coord `json:"segments"`
	Reason    string         `json:"reason"`
	CreatedAt time.Time      `json:"created_at"`
}

// New constructs an empty store.
func New() *Store {
	return &Store{
		routes:    make(map[domain.RouteID]domain.Route),
		tasks:     make(map[domain.TaskID]domain.Task),
		reports:   make(map[domain.ReportID]domain.Report),
		incidents: make(map[domain.IncidentID]domain.Incident),
		terminals: make(map[domain.TerminalID]domain.Terminal),
	}
}

func (s *Store) nextID(prefix string) string {
	s.seq++
	return fmt.Sprintf("%s-%d", prefix, s.seq)
}

// ---- Routes ---------------------------------------------------------------

func (s *Store) AddRoute(r domain.Route) domain.Route {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.ID == "" {
		r.ID = domain.RouteID(s.nextID("route"))
	}
	s.routes[r.ID] = r
	return r
}

func (s *Store) Route(id domain.RouteID) (domain.Route, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.routes[id]
	return r, ok
}

// ---- Tasks ----------------------------------------------------------------

// AssignTask creates a patrol task. It enforces the closure rule: a non-
// authorized entry assignment is rejected while a closure window is active.
func (s *Store) AssignTask(t domain.Task) (domain.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, active := domain.ActiveClosure(t.AssignedAt, s.closures); active && !t.Authorized {
		return domain.Task{}, fmt.Errorf("entry rejected: closure period in effect")
	}
	if t.ID == "" {
		t.ID = domain.TaskID(s.nextID("task"))
	}
	if t.AssignedAt.IsZero() {
		t.AssignedAt = time.Now()
	}
	t.Status = domain.TaskPending
	s.tasks[t.ID] = t
	return t, nil
}

func (s *Store) Task(id domain.TaskID) (domain.Task, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	return t, ok
}

// MutateTask runs fn against the task while holding the store lock, so domain
// state transitions (check-in, completion, interrupt) are atomic.
func (s *Store) MutateTask(id domain.TaskID, fn func(*domain.Task) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s not found", id)
	}
	if err := fn(&t); err != nil {
		return err
	}
	s.tasks[id] = t
	return nil
}

// Tasks returns a sorted snapshot of all tasks.
func (s *Store) Tasks() []domain.Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.Task, 0, len(s.tasks))
	for _, t := range s.tasks {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// TasksByStatus returns tasks whose status matches.
func (s *Store) TasksByStatus(st domain.TaskStatus) []domain.Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.Task
	for _, t := range s.tasks {
		if t.Status == st {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// ActiveTasks returns in_progress tasks, the set monitored for recovery.
func (s *Store) ActiveTasks() []domain.Task {
	return s.TasksByStatus(domain.TaskInProgress)
}

// ---- Check-ins ------------------------------------------------------------

// SubmitCheckIn atomically applies a check-in to its task. It loads the
// task's route for deviation checks and delegates validation to the domain.
func (s *Store) SubmitCheckIn(ci domain.CheckIn, policy domain.CheckInPolicy) (added bool, warnings []domain.Warning, err error) {
	var route domain.Route
	err = s.MutateTask(ci.TaskID, func(t *domain.Task) error {
		if t.RouteID != "" {
			if r, ok := s.routeLocked(t.RouteID); ok {
				route = r
			}
		}
		var e error
		added, warnings, e = t.AddCheckIn(ci, route, policy)
		return e
	})
	return added, warnings, err
}

// routeLocked reads a route assuming the store mutex is already held.
func (s *Store) routeLocked(id domain.RouteID) (domain.Route, bool) {
	r, ok := s.routes[id]
	return r, ok
}

// ---- Reports --------------------------------------------------------------

func (s *Store) SubmitReport(r domain.Report) domain.Report {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.ID == "" {
		r.ID = domain.ReportID(s.nextID("report"))
	}
	r.Status = domain.ReportSubmitted
	if r.SubmittedAt.IsZero() {
		r.SubmittedAt = time.Now()
	}
	s.reports[r.ID] = r
	return r
}

func (s *Store) ReviewReport(id domain.ReportID, chief domain.StationID, at time.Time, approved bool, note string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.reports[id]
	if !ok {
		return fmt.Errorf("report %s not found", id)
	}
	if err := r.Review(chief, at, approved, note); err != nil {
		return err
	}
	s.reports[id] = r
	return nil
}

func (s *Store) Report(id domain.ReportID) (domain.Report, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.reports[id]
	return r, ok
}

func (s *Store) Reports() []domain.Report {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.Report, 0, len(s.reports))
	for _, r := range s.reports {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// ---- Incidents ------------------------------------------------------------

// ReportIncident atomically validates and stores an incident. It deduplicates
// by ClientRef so offline retransmission never creates duplicate records.
func (s *Store) ReportIncident(inc domain.Incident) (domain.Incident, bool, error) {
	if err := inc.Validate(); err != nil {
		return domain.Incident{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if inc.ClientRef != "" {
		for _, ex := range s.incidents {
			if ex.DuplicateOf(inc) {
				return ex, false, nil // idempotent: return existing
			}
		}
	}
	if inc.ID == "" {
		inc.ID = domain.IncidentID(s.nextID("incident"))
	}
	inc.Status = domain.IncidentReported
	if inc.ReportedAt.IsZero() {
		inc.ReportedAt = time.Now()
	}
	s.incidents[inc.ID] = inc
	return inc, true, nil
}

func (s *Store) Incident(id domain.IncidentID) (domain.Incident, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i, ok := s.incidents[id]
	return i, ok
}

func (s *Store) Incidents() []domain.Incident {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.Incident, 0, len(s.incidents))
	for _, i := range s.incidents {
		out = append(out, i)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// IncidentsPendingSync returns incidents still awaiting bureau sync.
func (s *Store) IncidentsPendingSync() []domain.Incident {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.Incident
	for _, i := range s.incidents {
		if i.Status == domain.IncidentReported {
			out = append(out, i)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// MutateIncident runs fn against an incident under the lock.
func (s *Store) MutateIncident(id domain.IncidentID, fn func(*domain.Incident) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i, ok := s.incidents[id]
	if !ok {
		return fmt.Errorf("incident %s not found", id)
	}
	if err := fn(&i); err != nil {
		return err
	}
	s.incidents[id] = i
	return nil
}

// ---- Allocations ----------------------------------------------------------

// RequestAllocation is the atomic "first submitted wins" operation. Under the
// lock it validates the request, enforces the closure rule, then checks every
// existing confirmed allocation for a double-booking conflict. The first
// request to acquire the lock is confirmed; a later conflicting request is
// rejected with a reschedule prompt.
func (s *Store) RequestAllocation(a domain.Allocation) (domain.Allocation, error) {
	if err := a.Validate(); err != nil {
		return a, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if cw, hit := domain.AnyClosureOverlap(a.StartAt, a.EndAt, s.closures); hit && !a.Authorized {
		a.Reject(time.Now(), "entry rejected: "+string(cw.Type)+" in effect; reschedule outside closure")
		s.allocs = append(s.allocs, a)
		return a, fmt.Errorf("allocation rejected: closure %s in effect", cw.Type)
	}
	for _, ex := range s.allocs {
		if a.OverlapsConfirmed(ex) {
			a.Reject(time.Now(), "resource already booked by "+ex.GroupID+"; please reschedule")
			s.allocs = append(s.allocs, a)
			return a, fmt.Errorf("allocation conflict: %s %s booked by %s", ex.Type, ex.ResourceID, ex.GroupID)
		}
	}
	a.ID = domain.AllocID(s.nextID("alloc"))
	a.RequestedAt = time.Now()
	a.Confirm(time.Now())
	s.allocs = append(s.allocs, a)
	return a, nil
}

func (s *Store) ReleaseAllocation(id domain.AllocID, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.allocs {
		if s.allocs[i].ID == id {
			return s.allocs[i].Release(at)
		}
	}
	return fmt.Errorf("allocation %s not found", id)
}

func (s *Store) Allocations() []domain.Allocation {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]domain.Allocation(nil), s.allocs...)
	return out
}

// ---- Closures -------------------------------------------------------------

func (s *Store) AddClosure(c domain.ClosureWindow) domain.ClosureWindow {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.ID == "" {
		c.ID = domain.ClosureID(s.nextID("closure"))
	}
	s.closures = append(s.closures, c)
	return c
}

func (s *Store) Closures() []domain.ClosureWindow {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]domain.ClosureWindow(nil), s.closures...)
	return out
}

func (s *Store) ActiveClosure(now time.Time) (domain.ClosureWindow, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return domain.ActiveClosure(now, s.closures)
}

// ---- Terminals ------------------------------------------------------------

func (s *Store) RegisterTerminal(tm domain.Terminal) domain.Terminal {
	s.mu.Lock()
	defer s.mu.Unlock()
	if tm.ID == "" {
		tm.ID = domain.TerminalID(s.nextID("term"))
	}
	tm.Status = domain.TerminalOnline
	tm.LastSeenAt = time.Now()
	s.terminals[tm.ID] = tm
	return tm
}

func (s *Store) Terminal(id domain.TerminalID) (domain.Terminal, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tm, ok := s.terminals[id]
	return tm, ok
}

func (s *Store) TouchHeartbeat(id domain.TerminalID, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tm, ok := s.terminals[id]
	if !ok {
		return fmt.Errorf("terminal %s not found", id)
	}
	tm.Touch(at)
	s.terminals[id] = tm
	return nil
}

// MutateTerminal runs fn against a terminal under the lock.
func (s *Store) MutateTerminal(id domain.TerminalID, fn func(*domain.Terminal) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tm, ok := s.terminals[id]
	if !ok {
		return fmt.Errorf("terminal %s not found", id)
	}
	if err := fn(&tm); err != nil {
		return err
	}
	s.terminals[id] = tm
	return nil
}

func (s *Store) Terminals() []domain.Terminal {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.Terminal, 0, len(s.terminals))
	for _, tm := range s.terminals {
		out = append(out, tm)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// ---- Recovery records -----------------------------------------------------

func (s *Store) AddTakeover(tk Takeover) Takeover {
	s.mu.Lock()
	defer s.mu.Unlock()
	if tk.ID == "" {
		tk.ID = s.nextID("takeover")
	}
	s.takeovers = append(s.takeovers, tk)
	return tk
}

func (s *Store) Takeovers() []Takeover {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Takeover(nil), s.takeovers...)
}

func (s *Store) AddRecoveryEvent(e domain.RecoveryEvent) domain.RecoveryEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, e)
	return e
}

func (s *Store) RecoveryEvents() []domain.RecoveryEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]domain.RecoveryEvent(nil), s.events...)
}

func (s *Store) AddNotification(n domain.ChiefNotification) domain.ChiefNotification {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n.ID == "" {
		n.ID = s.nextID("notif")
	}
	s.notifications = append(s.notifications, n)
	return n
}

func (s *Store) Notifications() []domain.ChiefNotification {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]domain.ChiefNotification(nil), s.notifications...)
}
