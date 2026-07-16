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
states:
  - id: submitted
    on_enter: [notify_applicant]
    transitions:
      - to: under_review
        requires_role: staff

  - id: under_review
    sla_hours: 72
    on_sla_breach: escalate_to_supervisor
    transitions:
      - to: needs_correction
        guard: has_missing_documents
      - to: approved
        guard: all_checks_passed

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
  no event side effects.
- **Guards gate conditional transitions.** `has_missing_documents` and
  `all_checks_passed` are registered Go functions; the engine evaluates
  them against the case's current data before allowing the move. YAML
  configures *when* those checks apply; new check *kinds* still require a
  small Go registration (and a deploy).
- **Role checks gate who can trigger a transition.** `requires_role: staff`
  is enforced by the engine, not by the caller.
- **Timed states can escalate on their own.** A case sitting in
  `under_review` for 72 hours is intended to fire `escalate_to_supervisor`
  without anyone polling for it (SLA scheduler is a stretch goal).
- **State only changes via an event.** Every transition is appended to an
  event log (`case_id, from_state, to_state, actor, reason, timestamp`).
  Current state is a projection of that log — typically a denormalized
  read model updated in the same transaction as the append, never edited
  on its own. The log is the audit trail; the projection is for cheap
  queries.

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

One Go module at the repo root; folders are packages, not separate modules:

- **`cmd/warden/`** — binary entrypoint; wires packages together.
- **`engine/`** — the state machine core: transition validation, guard
  evaluation, event emission. No knowledge of HTTP or the database.
- **`store/`** — event persistence and the read-model projection (current
  state, per-case history) built from the event log. Backed by SQLite for
  the MVP (zero ops, fine for a single process). The store is behind an
  interface so a PostgreSQL driver can land later without touching the
  engine.
- **`scheduler/`** — SLA tracking. A single dispatcher goroutine holds a
  min-heap of deadlines rather than spawning one goroutine per timer, so it
  stays cheap at scale.
- **`api/`** — the REST layer: create a case, attempt a transition, fetch a
  case's history.
- **`workflows/`** — example workflow definitions (`building_permit.yaml`,
  `business_license.yaml`) used as fixtures and demos (data, not a Go
  package unless embedded).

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

**Prerequisites:** Go 1.22+. No separate database server — SQLite is a local file.

```bash
git clone https://github.com/nathanctay/warden.git
cd warden
go run ./cmd/warden --workflows workflows/
```

The server loads every `*.yaml` definition in that directory. Actor identity
on the API is a trust-the-caller string for now (e.g. `staff:tom`); real
authentication is out of scope for the MVP.

```bash
# create a case
curl -X POST localhost:8080/cases \
  -d '{"workflow": "building_permit", "applicant": "jane@example.com"}'

# attempt a transition (actor encodes role for MVP role checks)
curl -X POST localhost:8080/cases/<id>/transition \
  -d '{"to": "under_review", "actor": "staff:tom"}'

# view full history
curl localhost:8080/cases/<id>/history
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

- [ ] State machine core with guards and role checks
- [ ] Config loader + definition validation
- [ ] Event-sourced persistence and case history projection
- [ ] Basic REST API
- [ ] One example workflow (`building_permit`)

**Stretch**

- [ ] SLA scheduler with heap-based dispatch and escalation actions
- [ ] Second example workflow (business license) to prove genericity
- [ ] PostgreSQL store driver (same `EventStore` interface as SQLite)
- [ ] Role/permission model beyond a single `requires_role` string
- [ ] Minimal admin UI for visualizing a case's transition history
- [ ] Tamper-evident event log (hash-chained events)

## License

MIT
