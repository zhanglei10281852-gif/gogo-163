package app

import (
	"context"
	"fmt"
	"time"

	"ecopatrol/internal/domain"
	"ecopatrol/internal/store"
)

// RecoveryService implements the device-disconnect failure-recovery flow: when a
// patrol group's terminal goes dark mid-patrol, it backtracks the trajectory
// from the last positioning point, assigns the remaining route segments to the
// nearest active group, and raises a chief review notification.
type RecoveryService struct {
	store    *store.Store
	clock    Clock
	staleFor time.Duration
}

// NewRecovery builds a recovery service. staleFor is how long a terminal may be
// silent before it is considered lost.
func NewRecovery(s *store.Store, clock Clock, staleFor time.Duration) *RecoveryService {
	return &RecoveryService{store: s, clock: clock, staleFor: staleFor}
}

// StaleFor returns the configured staleness threshold.
func (r *RecoveryService) StaleFor() time.Duration { return r.staleFor }

// ScanAndRecover inspects every active task whose terminal is stale and still
// marked online, triggering HandleDeviceDisconnect for each. It is the loop
// driven by the recovery background worker.
func (r *RecoveryService) ScanAndRecover(ctx context.Context) (int, error) {
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	now := r.clock.Now()
	handled := 0
	for _, t := range r.store.ActiveTasks() {
		if ctx.Err() != nil {
			break
		}
		if !t.DeviceOnline {
			continue
		}
		tm, ok := r.store.Terminal(t.TerminalID)
		if !ok {
			continue // no terminal to monitor: cannot detect loss
		}
		if tm.Stale(now, r.staleFor) {
			if _, err := r.HandleDeviceDisconnect(t.ID); err == nil {
				handled++
			}
		}
	}
	return handled, nil
}

// HandleDeviceDisconnect performs the recovery for a single task:
//  1. mark the task interrupted (it leaves the active set, so recovery is
//     idempotent and will not reprocess it);
//  2. backtrack the trajectory to the last positioning point and compute the
//     remaining route segments;
//  3. find the nearest active patrol group and assign it the remaining
//     segments (or record that none was available);
//  4. raise a chief review notification.
func (r *RecoveryService) HandleDeviceDisconnect(taskID domain.TaskID) (domain.RecoveryEvent, error) {
	now := r.clock.Now()
	t, ok := r.store.Task(taskID)
	if !ok {
		return domain.RecoveryEvent{}, fmt.Errorf("task %s not found", taskID)
	}
	if t.Status != domain.TaskInProgress {
		return domain.RecoveryEvent{}, fmt.Errorf("task %s is not active (status=%s)", taskID, t.Status)
	}

	route, _ := r.store.Route(t.RouteID)
	lastIndex, _ := domain.NearestVertexIndex(t.LastCoord, route.Path)
	var remaining []domain.Coord
	if lastIndex >= 0 && lastIndex+1 < len(route.Path) {
		remaining = route.Path[lastIndex+1:]
	} else if lastIndex < 0 {
		remaining = route.Path
	}

	// Step 1: interrupt the task and mark its terminal offline.
	if err := r.store.MutateTask(taskID, func(tk *domain.Task) error {
		return tk.Interrupt(now)
	}); err != nil {
		return domain.RecoveryEvent{}, err
	}
	if t.TerminalID != "" {
		_ = r.store.MutateTerminal(t.TerminalID, func(tm *domain.Terminal) error {
			tm.MarkOffline()
			return nil
		})
	}

	// Step 2/3: find nearest active group (now excludes this interrupted task).
	ev := domain.RecoveryEvent{
		Type:           domain.RecoveryNoTakeover,
		TaskID:         taskID,
		LastCoord:      t.LastCoord,
		LastSeenAt:     t.LastSeenAt,
		Segments:       len(remaining),
		ChiefStationID: t.StationID,
		CreatedAt:      now,
	}
	if nearest, dist, found := r.nearestActiveTask(taskID, t.LastCoord); found {
		tk := store.Takeover{
			FromTask:  taskID,
			ToTask:    nearest.ID,
			Segments:  remaining,
			Reason:    fmt.Sprintf("device lost; nearest group %.0fm away", dist),
			CreatedAt: now,
		}
		r.store.AddTakeover(tk)
		_ = r.store.MutateTask(nearest.ID, func(nt *domain.Task) error {
			nt.TakeoverSegments = append(nt.TakeoverSegments, remaining...)
			return nil
		})
		ev.Type = domain.RecoveryTakeover
		ev.TakeoverTaskID = nearest.ID
		ev.Reason = tk.Reason
	} else {
		ev.Reason = "device lost; no neighbouring active group available"
	}

	r.store.AddRecoveryEvent(ev)
	r.store.AddNotification(domain.ChiefNotification{
		TaskID:    taskID,
		StationID: t.StationID,
		Reason:    "patrol interrupted by device loss; review takeover",
		CreatedAt: now,
	})
	return ev, nil
}

// nearestActiveTask returns the in-progress task (other than exclude) whose last
// known position is closest to ref, plus the distance.
func (r *RecoveryService) nearestActiveTask(exclude domain.TaskID, ref domain.Coord) (domain.Task, float64, bool) {
	var best domain.Task
	bestDist := -1.0
	found := false
	for _, t := range r.store.ActiveTasks() {
		if t.ID == exclude {
			continue
		}
		if t.LastCoord.Lat == 0 && t.LastCoord.Lng == 0 {
			continue
		}
		d := domain.Haversine(ref, t.LastCoord)
		if !found || d < bestDist {
			best = t
			bestDist = d
			found = true
		}
	}
	return best, bestDist, found
}
