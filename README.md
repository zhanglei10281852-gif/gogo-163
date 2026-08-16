# ecopatrol

A self-contained Go backend for the ecological patrol management of a nature
reserve. It coordinates **rangers**, **station chiefs**, and **reserve-bureau
dispatchers** around three shared resources — patrol routes, patrol vehicles,
and handheld terminals (plus drones) — and implements the daily patrol,
reporting, emergency-escalation, resource-booking, closure-enforcement, and
device-disconnect recovery flows.

The project is intentionally dependency-free: it uses only the Go standard
library, so `go mod tidy`/`go mod verify` are trivial and the service runs with
no database or external accounts.

## Layout

- `cmd/server` — HTTP entrypoint, wires and starts background workers.
- `internal/domain` — pure domain model and state machines (patrol, resource,
  incident, closure, recovery).
- `internal/store` — thread-safe in-memory persistence; the single concurrency
  boundary for atomic invariants (first-submitted-wins booking, offline dedup,
  closure enforcement).
- `internal/app` — application services: use-case orchestration, idempotent
  offline retransmission, incident bureau-sync with retry/SLA, and the
  device-disconnect recovery orchestrator.
- `internal/worker` — background loops: incident sync and device recovery,
  fully context-driven for clean shutdown.
- `internal/transport` — HTTP API using Go 1.22+ method/path routing.
- `internal/config` — config loading with production defaults.

## Run locally

```bash
go run ./cmd/server
# ecopatrol listening on :49008
```

The default address is `:49008`. Override with the `ECOPATROL_HTTP_ADDR`
environment variable or a custom config file (`-config path/to/config.json`).

## Main HTTP API

| Method | Path | Role / Purpose |
|-------|------|----------------|
| `GET`  | `/healthz` | liveness |
| `POST` | `/api/routes` | register a patrol route |
| `POST` | `/api/tasks` | chief assigns a patrol task (closure-protected) |
| `GET`  | `/api/tasks` | list tasks (`?status=in_progress`) |
| `GET`  | `/api/tasks/{id}` | task detail incl. check-ins/warnings |
| `POST` | `/api/tasks/{id}/checkins` | ranger check-in (idempotent on `client_ref`) |
| `POST` | `/api/tasks/{id}/checkins:batch` | flush an offline buffer (dedup) |
| `POST` | `/api/tasks/{id}/complete` | finalize a patrol |
| `POST` | `/api/tasks/{id}/reports` | submit a patrol report |
| `POST` | `/api/reports/{id}/review` | chief approves/rejects a report |
| `POST` | `/api/incidents` | report fire/poaching/pest (fire needs photo) |
| `GET`  | `/api/incidents` | list incidents |
| `POST` | `/api/incidents/{id}/ack` | bureau acknowledgement |
| `POST` | `/api/allocations` | book a vehicle/drone/terminal (conflict -> 409) |
| `POST` | `/api/allocations/{id}/release` | release a booking |
| `POST` | `/api/closures` | register a closure / high-fire-risk window |
| `POST` | `/api/terminals` | register a handheld terminal |
| `POST` | `/api/terminals/{id}/heartbeat` | terminal heartbeat |
| `GET`  | `/api/recovery` | recovery events, takeovers, chief notifications |

## Key business rules implemented

- **Check-in interval** must not exceed 15 minutes; a longer gap records an
  `interval_violation` warning.
- **Route deviation** beyond 50 metres records a `deviation` warning.
- **Fire incidents** must carry a geotagged, timestamped photo and are synced to
  the bureau within a 2-minute SLA, with automatic retry and overdue flagging.
- **Resource booking** is atomic: the same vehicle/drone/terminal cannot be
  double-booked; on conflict the first submission wins and the later one is
  rejected with a reschedule prompt (`409 Conflict`).
- **Closure periods** reject every non-authorized entry (`403`).
- **Offline terminals** cache check-ins/incidents; on reconnect the data is
  retransmitted and de-duplicated by `client_ref`/timestamp.
- **Device loss** mid-patrol triggers trajectory backtracking, assignment of the
  remaining route segments to the nearest active group, and a chief review
  notification.

## Tests

```bash
go test -timeout=120s -count=1 ./...
```

Tests cover normal paths, error paths, state transitions, concurrency
(first-submitted-wins under 32 goroutines), context cancellation, and failure
recovery (incident retry, device-disconnect takeover). No external service is
required.

## Docker

Build and run on the default port 49008:

```bash
docker build -t ecopatrol .
docker run --rm -p 49008:49008 ecopatrol
```

Multi-architecture builds (amd64 + arm64) are supported via buildx:

```bash
docker buildx build --platform linux/amd64,linux/arm64 -t ecopatrol .
```

The final image is `FROM scratch` and contains only the static binary and
`config.json`, exposing port 49008.
