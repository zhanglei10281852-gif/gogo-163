// Package app contains the application services that orchestrate use cases
// across the store and domain. It is where cross-cutting flows live: offline
// retransmission with dedup, incident bureau-sync with retry/SLA, and the
// closure/conflict enforcement exposed to the transport layer.
package app

import (
	"context"
	"time"

	"ecopatrol/internal/domain"
	"ecopatrol/internal/store"
)

// Clock abstracts time so deterministic tests can drive state machines and
// SLA windows without sleeping.
type Clock interface {
	Now() time.Time
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

// RealClock returns the wall-clock implementation.
func RealClock() Clock { return realClock{} }

// BureauSyncer pushes an incident to the reserve management bureau. The
// production implementation is local (always reachable); tests inject a
// flaky implementation to exercise retry and failure recovery.
type BureauSyncer interface {
	Sync(ctx context.Context, inc domain.Incident) error
}

// LocalBureauSyncer simulates a reachable bureau endpoint with no external
// dependencies.
type LocalBureauSyncer struct{}

// Sync always succeeds, modelling a healthy bureau link.
func (LocalBureauSyncer) Sync(context.Context, domain.Incident) error { return nil }

// SyncResult summarises a single sync sweep.
type SyncResult struct {
	Synced int
	Failed int
}

// Service is the application service facade. It is safe for concurrent use
// because every mutating invariant is committed atomically in the store.
type Service struct {
	store  *store.Store
	clock  Clock
	policy domain.CheckInPolicy
	sla    time.Duration
	syncer BureauSyncer
}

// Option configures a Service.
type Option func(*Service)

// WithClock injects a clock (used by tests).
func WithClock(c Clock) Option { return func(s *Service) { s.clock = c } }

// WithSyncer injects a bureau syncer (used by tests).
func WithSyncer(b BureauSyncer) Option { return func(s *Service) { s.syncer = b } }

// WithPolicy overrides the check-in validation policy.
func WithPolicy(p domain.CheckInPolicy) Option { return func(s *Service) { s.policy = p } }

// WithSLA overrides the incident sync SLA.
func WithSLA(d time.Duration) Option { return func(s *Service) { s.sla = d } }

// New constructs a Service with production defaults.
func New(s *store.Store, opts ...Option) *Service {
	svc := &Service{
		store:  s,
		clock:  realClock{},
		policy: domain.DefaultCheckInPolicy(),
		sla:    2 * time.Minute,
		syncer: LocalBureauSyncer{},
	}
	for _, o := range opts {
		o(svc)
	}
	return svc
}

// Store exposes the underlying store for components (workers, recovery) that
// need direct repository access.
func (s *Service) Store() *store.Store { return s.store }

// Clock returns the service clock.
func (s *Service) Clock() Clock { return s.clock }

// ---- Setup ----------------------------------------------------------------

// AddRoute registers a patrol route.
func (s *Service) AddRoute(r domain.Route) domain.Route { return s.store.AddRoute(r) }

// AddClosure registers a closure / restricted-entry window.
func (s *Service) AddClosure(c domain.ClosureWindow) domain.ClosureWindow {
	return s.store.AddClosure(c)
}

// RegisterTerminal registers a handheld terminal.
func (s *Service) RegisterTerminal(tm domain.Terminal) domain.Terminal {
	return s.store.RegisterTerminal(tm)
}

// ---- Patrol tasks ---------------------------------------------------------

// AssignTask has the station chief dispatch a patrol task to a ranger by grid.
// The store enforces the closure rule on assignment.
func (s *Service) AssignTask(t domain.Task) (domain.Task, error) {
	if t.AssignedAt.IsZero() {
		t.AssignedAt = s.clock.Now()
	}
	return s.store.AssignTask(t)
}

// SubmitCheckIn records a ranger check-in. It is idempotent on ClientRef, so a
// live check-in and an offline-retransmitted check-in are unified. It also
// refreshes the terminal heartbeat, keeping device-disconnect detection fresh.
func (s *Service) SubmitCheckIn(ci domain.CheckIn) (added bool, warnings []domain.Warning, err error) {
	if ci.At.IsZero() {
		ci.At = s.clock.Now()
	}
	added, warnings, err = s.store.SubmitCheckIn(ci, s.policy)
	if err != nil || !added {
		return added, warnings, err
	}
	if t, ok := s.store.Task(ci.TaskID); ok && t.TerminalID != "" {
		_ = s.store.TouchHeartbeat(t.TerminalID, ci.At)
	}
	return added, warnings, nil
}

// SubmitBatchCheckIns flushes a terminal's locally-cached check-ins after an
// outage. Each is applied idempotently, so retransmission never duplicates
// records. It returns the number of genuinely new check-ins stored.
func (s *Service) SubmitBatchCheckIns(taskID domain.TaskID, items []domain.CheckIn) int {
	added := 0
	for _, ci := range items {
		ci.TaskID = taskID
		ok, _, err := s.SubmitCheckIn(ci)
		if err == nil && ok {
			added++
		}
	}
	return added
}

// CompleteTask finalises an in-progress patrol.
func (s *Service) CompleteTask(id domain.TaskID) error {
	return s.store.MutateTask(id, func(t *domain.Task) error { return t.Complete(s.clock.Now()) })
}

// SubmitReport creates a patrol report for chief review.
func (s *Service) SubmitReport(r domain.Report) domain.Report {
	if r.SubmittedAt.IsZero() {
		r.SubmittedAt = s.clock.Now()
	}
	return s.store.SubmitReport(r)
}

// ReviewReport records the chief's decision on a submitted report.
func (s *Service) ReviewReport(id domain.ReportID, chief domain.StationID, approved bool, note string) error {
	return s.store.ReviewReport(id, chief, s.clock.Now(), approved, note)
}

// ---- Incidents ------------------------------------------------------------

// ReportIncident accepts an emergency report. Fire incidents must carry a
// geotagged photo. It is idempotent on ClientRef for offline retransmission.
func (s *Service) ReportIncident(inc domain.Incident) (domain.Incident, bool, error) {
	if inc.ReportedAt.IsZero() {
		inc.ReportedAt = s.clock.Now()
	}
	return s.store.ReportIncident(inc)
}

// SyncIncidents pushes all pending incidents to the bureau, marking them synced
// on success or recording a retry attempt (and an overdue flag if the SLA is
// breached) on failure. This is the two-minute fire-sync recovery loop.
func (s *Service) SyncIncidents(ctx context.Context) SyncResult {
	now := s.clock.Now()
	pending := s.store.IncidentsPendingSync()
	res := SyncResult{}
	for _, inc := range pending {
		if ctx.Err() != nil {
			break
		}
		if err := s.syncer.Sync(ctx, inc); err == nil {
			_ = s.store.MutateIncident(inc.ID, func(i *domain.Incident) error {
				i.MarkSynced(now)
				return nil
			})
			res.Synced++
			continue
		}
		_ = s.store.MutateIncident(inc.ID, func(i *domain.Incident) error {
			i.RecordSyncAttempt()
			if i.IsOverdue(now, s.sla) {
				i.MarkOverdue()
			}
			return nil
		})
		res.Failed++
	}
	return res
}

// AcknowledgeIncident records the bureau's confirmation of a synced incident.
func (s *Service) AcknowledgeIncident(id domain.IncidentID, by string) error {
	return s.store.MutateIncident(id, func(i *domain.Incident) error {
		return i.Acknowledge(by, s.clock.Now())
	})
}

// ---- Resources ------------------------------------------------------------

// RequestAllocation books a shared resource. On conflict the first submission
// wins and the caller receives an error carrying a reschedule prompt.
func (s *Service) RequestAllocation(a domain.Allocation) (domain.Allocation, error) {
	return s.store.RequestAllocation(a)
}

// ReleaseAllocation frees a confirmed booking.
func (s *Service) ReleaseAllocation(id domain.AllocID) error {
	return s.store.ReleaseAllocation(id, s.clock.Now())
}

// ---- Terminal heartbeats --------------------------------------------------

// Heartbeat records a terminal heartbeat.
func (s *Service) Heartbeat(id domain.TerminalID) error {
	return s.store.TouchHeartbeat(id, s.clock.Now())
}

// ---- Read accessors (for transport / recovery) ----------------------------

func (s *Service) Task(id domain.TaskID) (domain.Task, bool) { return s.store.Task(id) }
func (s *Service) Tasks() []domain.Task                      { return s.store.Tasks() }
func (s *Service) Reports() []domain.Report                  { return s.store.Reports() }
func (s *Service) Incidents() []domain.Incident              { return s.store.Incidents() }
func (s *Service) Allocations() []domain.Allocation          { return s.store.Allocations() }
func (s *Service) Closures() []domain.ClosureWindow          { return s.store.Closures() }
func (s *Service) Terminals() []domain.Terminal              { return s.store.Terminals() }
func (s *Service) RecoveryEvents() []domain.RecoveryEvent    { return s.store.RecoveryEvents() }
func (s *Service) Takeovers() []store.Takeover               { return s.store.Takeovers() }
func (s *Service) Notifications() []domain.ChiefNotification { return s.store.Notifications() }
