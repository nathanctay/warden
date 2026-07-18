# Warden

A declarative workflow and case-management engine, written in Go.

Warden is designed so you can define multi-step approval processes — permits,
licenses, reviews, tickets, anything that moves through named states with
rules about who can move it and when — as configuration, not hardcoded
branching. The engine enforces the state machine, appends every transition
as an immutable event, and (as a stretch goal) escalates cases that breach
their SLA. Point it at a new process by writing YAML for the topology;
register new guard or action *kinds* in Go when you need them.

This project exists to explore how far a config-driven state machine can go
before it needs to become a full BPMN engine, and to build something close
to the workflow cores that power case-management software in regulated
domains (permitting, licensing, code enforcement, compliance).

## Why this exists

Most "workflow" code I've seen is a status column and a pile of `if`
statements. That works until a second process needs slightly different
rules, and then it's a pile of `if` statements with a flag in it. Warden is
an attempt to pull the actual invariant — "a case is a state machine with
guarded transitions, timed escalation, and an append-only history" — out
into a reusable core, and treat everything process-specific as data.

## Status

Early / actively developed. Not production-ready. See [Roadmap](#roadmap)
for what is MVP vs stretch.

## How it works

A process is defined once, as a workflow definition:

```yaml
name: building_permit
version: 1
initial: submitted

states:
  - id: submitted
    transitions:
      - to: under_review
        requires_role: staff

  - id: under_review
    transitions:
      - to: needs_correction
        requires_role: staff
      - to: approved
        requires_role: staff

  - id: needs_correction
    transitions:
      - to: under_review

  - id: approved
    terminal: true
```

Warden loads this, and from then on:

- **Every transition is checked against the definition.** You can't move a
  case from `submitted` straight to `approved` — the engine doesn't know
  that edge exists, so it rejects the attempt. Illegal transitions leave
  no mutating store side effects.
- **Role checks gate who can trigger a transition.** `requires_role: staff`
  is enforced by the engine. The demo workflow uses staff roles for
  decisions rather than applicant-writable boolean guards.
- **Optional guards** are registered Go functions evaluated against
  **persisted** case data only; data updates are full replaces and are
  only allowed on unguarded transitions. Field-level patching is deferred
  to a new workflow version with an explicit object-patch contract; it will
  not retroactively change v1/v2 behavior.
- **Optimistic concurrency:** transitions require `expected_version`.
- **SLA:** optional `sla_hours` + `on_sla_breach.to` on a state. Breach is a
  version-fenced transition by actor `system:scheduler` (role `system`).
  A saturated worker queue retains due timers and emits rate-limited lag
  warnings. General `on_enter` actions are not implemented yet.
- **State only changes via an event.** Every transition is appended to an
  event log. Current state is a projection updated in the same
  transaction. The log is the audit trail.
- **Applied migrations are checked at startup.** Warden records SHA-256 of
  the exact migration bytes and rejects edited or missing applied files.
  Existing databases establish their checksum baseline on the first
  checksum-aware open, so earlier edits cannot be detected retroactively.

Two workflow definitions (a building permit and a business license, say)
run through the same engine binary with no code differences between them.
That's the property the project is testing.

## Architecture

```
                        ┌────────────────────┐
   YAML workflow  ───▶  │  definition loader  │
   definitions          └──────────┬─────────┘
                                   │ parsed + validated
                                   ▼
┌───────────┐   HTTP   ┌────────────────────┐        ┌─────────────────┐
│  REST API │ ───────▶ │   state machine     │◀──────▶│  guard / action  │
│ (net/http)│          │       core          │        │    registry      │
└───────────┘          └──────────┬─────────┘        └─────────────────┘
                                  │ append-only events
                                  ▼
                        ┌────────────────────┐        ┌──────────────────┐
                        │   event store      │◀──────▶│  SLA scheduler    │
                        │   (SQLite now;     │        │  (goroutine +     │
                        │    Postgres later) │        │   min-heap timers)│
                        └────────────────────┘        └──────────────────┘
```

One Go module at the repo root; packages live under `internal/`:

- **`cmd/warden/`** — binary entrypoint; wires packages together.
- **`internal/engine/`** — the state machine core: transition validation, guard
  evaluation, event emission. No knowledge of HTTP or the database.
- **`internal/store/`** — event persistence and the read-model projection (current
  state, per-case history) built from the event log. Backed by SQLite for
  the MVP (zero ops, fine for a single process). The store is behind an
  interface so a PostgreSQL driver can land later without touching the
  engine.
- **`internal/scheduler/`** — SLA tracking. One dispatcher + bounded worker
  pool; min-heap by next attempt time; version-fenced declarative breach.
- **`internal/api/`** — the REST layer: create a case, attempt a transition,
  fetch a case's history.
- **`workflows/`** — versioned example workflow definitions (`building_permit.yaml`
  and `building_permit_v2.yaml`)
  used as fixtures and demos (data, not a Go package).

## Non-goals

- Not a full BPMN / Camunda-style engine
- Not a form builder or document-management system
- Not multi-tenant SaaS or production auth/IAM

## Tech stack

- Go (stdlib `net/http`, no framework)
- SQLite for the event store (PostgreSQL planned later)
- YAML for workflow definitions
- `go test` + a scenario-based test harness for state machine correctness

## Getting started

**Prerequisites:** Go 1.25+ (module currently pins `go 1.26.3`; `modernc.org/sqlite` needs ≥1.25). No separate database server — SQLite is a local file.

```bash
git clone https://github.com/nathanctay/warden.git
cd warden

# create users (interactive password, or --password-file for scripts)
go run ./cmd/warden user add --username jane --subject jane --roles applicant --db warden.db
go run ./cmd/warden user add --username tom --subject tom --roles staff --db warden.db

go run ./cmd/warden serve --workflows workflows --db warden.db
```

Defaults to `127.0.0.1:8080` (**loopback only** — non-loopback binds are refused).
Open `http://127.0.0.1:8080/` for the case viewer (sign-in required). Sessions are
opaque cookies; mutating and read case APIs require a session. Event actors are derived
from the session principal: role-gated transitions record `role:subject`; unrestricted
actions record `user:subject`. Omit `workflow_version` to use the highest loaded version
for that name. Workflow `requires_role` checks still apply (wrong role → 403).

```bash
# login (stores cookie in jar)
curl -s -c jar -b jar -X POST 127.0.0.1:8080/auth/login \
  -H 'Content-Type: application/json' \
  -d '{"username":"jane","password":"<your password>"}'

# create a case (audit actor is user:<subject> when create is unrestricted)
curl -s -c jar -b jar -X POST 127.0.0.1:8080/cases \
  -H 'Content-Type: application/json' \
  -d '{"workflow":"building_permit","data":{"applicant":"jane@example.com"}}'

# transition as tom (expected_version is required)
curl -s -c jar -b jar -X POST 127.0.0.1:8080/auth/login \
  -H 'Content-Type: application/json' \
  -d '{"username":"tom","password":"<your password>"}'
curl -s -c jar -b jar -X POST 127.0.0.1:8080/cases/<id>/transition \
  -H 'Content-Type: application/json' \
  -d '{"to":"under_review","expected_version":1}'

# get case / history / list
curl -s -c jar -b jar 127.0.0.1:8080/cases/<id>
curl -s -c jar -b jar '127.0.0.1:8080/cases/<id>/history?limit=50'
curl -s -c jar -b jar '127.0.0.1:8080/cases?state=under_review&limit=50'
```

## Testing philosophy

The state machine core is the part that has to be provably correct, so it's
tested as a set of scenarios rather than isolated unit tests: given a
workflow definition and a sequence of transition attempts (some valid, some
not — wrong role, missing guard, skipped state), assert the resulting event
log and final state match exactly. Illegal transitions must be rejected
without side effects. This is the same style I'd want to see in any
system where "the audit log is wrong" is not an acceptable failure mode.

## Roadmap

**MVP**

- [x] State machine core with guards and role checks
- [x] Config loader + definition validation
- [x] Event-sourced persistence and case history projection
- [x] Basic REST API
- [x] One example workflow (`building_permit`)

**Stretch**

- [x] SLA scheduler with heap-based dispatch and escalation actions
- [ ] Second example workflow (business license) to prove genericity
- [ ] PostgreSQL store driver (same `EventStore` interface as SQLite)
- [x] Case viewer UI (read-only list, detail, transition history)
- [x] Session authentication (loopback HTTP, Argon2id, auth-gated `/cases*`)
- [ ] Tamper-evident event log (hash-chained events)
- [ ] General `on_enter` actions / durable outbox
- [ ] Field-level / role-gated object patching in a new workflow version
- [x] Multi-role principals (`subject` + roles; singular YAML `requires_role` still)
- [ ] `requires_any_role` in workflow YAML

## License

MIT
