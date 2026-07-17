# Agent context — Warden

Living notes for agents (and future you) picking up this repo. Prefer this file over rediscovering decisions from chat.

## What this project is

Warden is a config-driven workflow / case-management engine in Go. Process topology lives in YAML; the engine enforces transitions, guards, and roles; persistence is event-sourced (append-only events + current-state projection). Demo target: building-permit-style workflows (GovWell-shaped), not a full BPMN suite.

README is the product brief. This file is the engineering memory.

## Module & layout

- Module: `github.com/nathanctay/warden`
- One Go module at repo root (not one module per folder)
- Packages live under `internal/` (binary, not a public library)
- Data dirs at repo root: `workflows/`, `migrations/`

```text
cmd/warden/           wires store + engine + api HTTP server
internal/engine/      state machine (implemented)
internal/store/       EventStore interface + SQLite impl (implemented)
internal/scheduler/   SLA timers (implemented: heap + worker + declarative breach)
internal/api/         REST HTTP (implemented)
migrations/           ordered *.sql applied by the store
workflows/            YAML defs (building_permit.yaml v1, building_permit_v2.yaml with SLA)
```

## Store — decisions that matter

### Contract (`internal/store/store.go`)

- Interface: `CreateCase`, `AppendTransition` return committed `(Case, error)`; `GetCase`, `ListCases`, `History`
- Sentinels: `ErrNotFound`, `ErrAlreadyExists`, `ErrConflict`, `ErrInvalid`
- `AppendTransition` returns `*ConflictError` with kind `version_mismatch` or `from_state_mismatch`; version mismatch wins when both differ. `ConflictError.Unwrap` preserves `errors.Is(err, ErrConflict)`. Engine/API intentionally collapse the detail to their existing generic conflict behavior.
- Cases/events pin `Workflow` + `WorkflowVersion` (required `>= 1` on create)
- `Case.Data` / `Event.Data` are `json.RawMessage` (opaque JSON). Do **not** use `map[string]any`. Empty case Data stores as `{}`.
- Every event stores a **post-transition data snapshot**. On `AppendTransition`, empty `e.Data` means leave case data unchanged (snapshot copies current); non-empty replaces case data in the same txn.
- `Event.Actor` must be non-blank (trimmed); otherwise `ErrInvalid`
- Case `version` on create is forced to **1**; each append does `version + 1` (event count)
- Writers must use the returned `Case` (store owns timestamps / normalization) — do not re-Get after write for the happy path

### SQLite impl (`internal/store/sqlite.go`)

- Driver: `modernc.org/sqlite` (pure Go, no CGO) — direct `require` in `go.mod`
- Open via `store.Open(path, migrationsDir)`, or `OpenWithOptions(path, migrationsDir, StoreOptions{Now: clock})` for construction-time clock injection. The path is **only** `:memory:` or a filesystem path (no raw DSNs/`file:` URIs).
- `buildDSN` constructs a proper `file:` URI with query values so `?` in filenames cannot steal pragmas; empty path is `ErrInvalid`
- DSN always sets `foreign_keys=1`, `busy_timeout=5000`, `_txlock=immediate`
- `:memory:` uses a **unique** `file:warden_mem_N?mode=memory&cache=shared` name per Open (independent stores must not share data)
- On-disk DB files are created/chmod’d to `0600` before open; only exact `:memory:` skips file prep (not a `mode=memory` substring match)
- `SetMaxOpenConns(1)` is intentional — don’t “optimize” away without revisiting locking
- `schema_migrations` table is created in Go (not in `001_init.sql`) so bootstrap isn’t chicken-and-egg
- Migration “already applied?” check runs **inside** the write transaction (after acquiring the lock), not before — avoids concurrent double-apply
- `schema_migrations.checksum` is a nullable Go-owned metadata column. Fresh migrations record lowercase SHA-256 of the exact SQL bytes; checksum equality skips, mismatch fails, and an applied migration missing from disk fails while the immediate migration transaction is held.
- Legacy NULL checksums are backfilled atomically without rerunning migration SQL or changing `applied_at`. This is trust on first checksum-aware open: migration edits made before that upgrade cannot be detected retroactively.
- Timestamps stored as **INTEGER Unix nanoseconds** (not RFC3339 strings — those don’t sort lexicographically)
- `ListCases` / `History` use keyset cursors; `Limit` must be `1..MaxPageSize` (1000) — API caps lower (100)
- List SQL builds only active filter predicates (no `? = '' OR …`); `ORDER BY updated_at DESC, id DESC`
- Store **owns** timestamps. `Open` uses `time.Now`; `OpenWithOptions` copies `StoreOptions.Now` into an unexported store field at construction (nil also defaults to `time.Now`). There is no exported mutable clock field.
- Event `workflow` always comes from the case row / `c.Workflow`, never trusted from the caller event on write
- `CreateCase` requires `e.FromState == ""` and `e.ToState == c.State`
- Birth events intentionally retain `from_state == ""`. State IDs cannot be blank, so the sentinel is unambiguous; NULL would add a table migration and nullable store/API types without current benefit.
- Events table has triggers blocking UPDATE/DELETE
- Unique/PK violations detected via `*sqlite.Error` codes 1555 / 2067

### Schema (`migrations/`)

- `001_init.sql`: tables `cases`, `events`; indexes `(case_id)` on events; `(workflow, state)` and `(state, updated_at)` on cases
- `002_list_index.sql`: `(updated_at, id)` for unfiltered list ordering
- `003_list_filter_indexes.sql`: filter/order indexes for workflow, state, and workflow+state filters, each followed by descending `(updated_at, id)` cursor order. Query-plan tests require the intended index without a temporary B-tree.
- Forward-only migrations once a durable DB exists

### What the store does *not* do

- No guard/role evaluation (engine)
- No HTTP (api)
- No Postgres driver yet (planned behind same interface)

## Review feedback already applied (2026-07-16)

From an external review of the first SQLite store; we verified claims before adopting:

**Done**

1. Integer nanosecond timestamps + list tiebreaker
2. FK / busy_timeout / immediate txlock in DSN (not one-shot `PRAGMA` Exec)
3. Store-stamped time, workflow from DB/case, birth-state invariant, `ErrInvalid`
4. Structured unique-violation detection
5. Comment on `SetMaxOpenConns(1)`; `_txlock=immediate` in DSN
6. `Ping` on open
7. Error wrapping on CRUD (sentinels still returned bare for `errors.Is`)
8. `scanCase` helper, empty slices, `var _ EventStore = (*SQLiteStore)(nil)`
9. Clock injection (later hardened to construction-time `OpenWithOptions`; no mutable `SQLiteStore.Now` remains)
10. Immutability triggers + `IF NOT EXISTS` on schema objects
11. `(state, updated_at)` index for future scheduler

**Deferred** — see `TODO.md`

**Explicitly rejected or downgraded from that review**

- Treating caller timestamps / `Event.ID` as a security threat model issue (API is already trust-the-caller for actor)
- JSON tags on store domain types (use API DTOs instead)
- `from_state NULL` instead of `''`; the empty string is now the resolved birth-event representation while state IDs remain nonblank
- Migration file checksums and the conflict-error split were deferred from this review and have since landed.

## Second store review (2026-07-16, later)

Verified then applied:

1. `Case.Data` → `json.RawMessage` (large-int preservation)
2. Migration applied-check moved inside the write txn
3. Unique in-memory DSN per `Open`
4. Reject blank `Actor`
5. Precreate/chmod DB file `0600`
6. Drop redundant blank import; `go mod tidy` so sqlite is direct
7. Stub `cmd/warden` unused-var fix so `go test ./...` compiles

Rejected: invented “80% coverage repo requirement” (none in-repo). List pagination landed with the API.

## Third store review (2026-07-16)

Verified and fixed: empty/`?`-containing paths could open the wrong DB and drop pragmas; `mode=memory` substring skipped chmod. Now filesystem-path-only URI construction + reject empty/URI paths; chmod skip only for `:memory:`.

## Store contract for engine (2026-07-16)

Applied before engine work:

1. `workflow_version` on `cases` and `events`
2. `data` snapshot column on `events`; optional data replace on append
3. `CreateCase` / `AppendTransition` return committed `Case`

## Engine (`internal/engine`)

Implemented MVP state machine.

### Layout

- `load.go` / `definition.go` — strict YAML (`KnownFields`) + structural validation
- `guards.go` / `demoguards.go` — registry; `DemoGuards()` is empty (approval is role-only)
- `actor.go` — `role:id` parsing
- `engine.go` — `New`, `CreateCase`, `Transition`
- `errors.go` — sentinels including `ErrOperational` (guard failures; cause text in `Error()`, not unwrap chain)
- Depends on narrow `caseStore` (`CreateCase` / `AppendTransition` / `GetCase`), not full `EventStore`

### Definition rules (MVP)

- Required: `name`, `version` (>=1), `initial`, `states`
- Optional: `create_requires_role` (default: any non-blank actor may create)
- Unsupported fields (`on_enter`, …) rejected by strict decode until implemented
- Optional per-state SLA: `sla_hours` + `on_sla_breach.to` (both or neither); forbidden on terminal; hours `1..MaxSLAHours`; breach edge must exist, no guard, `requires_role` empty or `system`
- No self-transitions; no duplicate `to` in one state; non-terminal must have transitions; terminal none
- Unreachable states rejected; names trimmed, case-sensitive
- `LoadDir` / `LoadFile` = parse + structural validate only
- `New(store, defs, guards, ids, reconciler, logger)` binds guards, fails on missing guard names, freezes compiled defs, and copies the injected operational logger; reconciler/logger may be nil (nil logger discards output)

### Runtime behavior

- Case IDs from injected `IDGenerator` (default UUID)
- Cases pin `(workflow, workflow_version)` at create
- **CreateCase** only allows the **highest loaded version** per workflow name (older versions stay loaded for existing cases)
- Missing loaded definition for a case → `ErrUnavailableDefinition` (not plain 404)
- Role failure → `ErrForbidden`; guard false → `ErrDenied`; guard error → `ErrOperational` (not Denied; underlying sentinels not in `errors.Is` chain)
- Illegal edge / terminal → `ErrIllegalTransition` (no mutating store call)
- **Guards see persisted `Current` data only.** `TransitionInput.Data` is a full JSON replace and is **rejected on guarded transitions** (`ErrInvalid`). Unguarded edges may update data (e.g. resubmit).
- `GuardContext` exposes `Current` + optional `ProposedData` (informational); slices are cloned before guard runs
- Malformed JSON in create/transition data → `ErrInvalid` before guards/store
- YAML files must be a single document (extra `---` docs rejected)
- Post-commit `CommitReconciler.ReconcileCommitted(case, *SLASpec)` (nil spec = cancel); must not affect create/transition success
- `ResolveSLA(case)` uses pinned workflow version; missing def → error
- `ApplySLABreach` is a version-fenced `system:scheduler` transition

### Demo workflow

`workflows/building_permit.yaml` (v1, no SLA) and `building_permit_v2.yaml` (active; 48h SLA → `escalated`). Empty `DemoGuards()`. New cases use the highest loaded version.

### Not in engine yet

- General `on_enter` actions / outbox delivery

## Scheduler (`internal/scheduler`)

- One dispatcher + bounded worker queue (default 1 worker); handlers never run on the dispatcher loop
- Timers are version-fenced (`CaseID`, `State`, `CaseVersion`, `EnteredAt`, `Deadline`, `Target`) plus internal `generation` / `NextAttemptAt`
- Heap orders by `NextAttemptAt` (retries), not only original `Deadline`
- Indefinite capped exponential backoff on operational failures; Done/stale/permanent remove the timer
- Full worker queue: due timers stay tracked and are retried soon (not dropped)
- Queue saturation logs capacity, case ID, nonnegative deadline lag, and per-generation saturation count through the injected logger. Warnings use the existing first-three-then-powers-of-two rate limit.
- Generation fencing discards canceled/replaced work already in the queue
- Lifecycle: `Start`/`Stop` idempotent; workers start in `Start` (not `New`); `Arm` before Start buffers; `Arm` after Stop → `ErrStopped`; `Stop(ctx)` cancels a scheduler-owned context, discards queued jobs, and all `Stop` callers wait on one completion channel
- A handler must not synchronously call `Stop`: `Stop` waits for in-flight handlers, including its caller. A handler may initiate `Stop` from another goroutine.
- Handler returns `Result{Outcome, Err}`; retries log with rate limiting; unknown outcomes removed
- Injectable `Clock`, `NewWaitTimer`, and `*log.Logger`; a nil logger discards output rather than using package-global logging
- Does **not** import engine defs; cmd rebuild pages cases and calls `ResolveSLA` then `Arm` before `Start`
- `ApplySLABreach` also checks the pinned SLA target matches the timer target

## API (`internal/api`)

Thin stdlib `net/http` server.

| Method | Path | Handler |
|--------|------|---------|
| POST | `/cases` | engine.CreateCase (`workflow_version` optional → active) |
| GET | `/cases` | store.ListCases (`workflow`, `state`, `limit`, `cursor`) |
| GET | `/cases/{id}` | store.GetCase |
| POST | `/cases/{id}/transition` | engine.Transition (`expected_version` required) |
| GET | `/cases/{id}/history` | store.History (`limit`, `cursor` = after event id) |

- List/history return `{ "items": [...], "next_cursor": "..." }`
- Body capped (`MaxBytesReader` 1 MiB); engine caps actor/reason/data sizes
- Trailing JSON rejected; 500 responses sanitized while internal details and response-marshal failures go only to the injected logger
- Snake_case DTOs; status: 404 / 409 / 403 / 400 / generic 500 (`ErrOperational` → 500)

## Later reviews (API polish)

Applied: guard failures no longer unwrap store sentinels into 404; store `MaxPageSize`; Go version docs; dynamic WHERE; unfiltered and filtered list-order indexes; README/AGENTCONTEXT accuracy.

### cmd/warden

- Default addr **`127.0.0.1:8080`** (loopback); non-loopback requires `--allow-insecure-remote`
- `http.Server` timeouts + graceful shutdown on SIGINT/SIGTERM; failed Shutdown forces `Close` and waits for the serve goroutine
- Wires scheduler before HTTP: construct scheduler (handler closes over `eng`) → `engine.New` with reconciler → paginated rebuild → `Start` → listen then log → serve; shutdown stops HTTP then scheduler
- `main` constructs one operational logger; `run(ctx, args, logger)` passes it to engine, scheduler, API, and the SLA reconciler. Nil package loggers discard rather than use `log.Default()`.
- Deferred teardown stops the scheduler before closing the store and logs both `scheduler stop result` and `store close result`; these lifecycle logs do not change returned errors.
- Flags: `--workflows`, `--db`, `--migrations`, `--addr`, `--allow-insecure-remote`

### Demo trust model

`building_permit` approval is **staff role only**. SLA escalation uses actor `system:scheduler` (role `system`).

### Data mutation boundary

- Workflow v1/v2 behavior is unchanged: transition `data` is a full JSON replacement, allowed only on unguarded transitions; guards inspect persisted `Current` data.
- Field-level / role-gated mutation is deferred to a new workflow version (v3+). It requires a distinct, explicit JSON-object patch contract, including deletion semantics; it will not be retrofitted into v1/v2.
- Roles are asserted by the caller today. A future mutation policy can enforce workflow rules over those asserted roles, but it cannot make fields a security-trusted fact until real authentication exists.

## Scheduler status

Implemented for declarative SLA breach. Deferred: general `on_enter` / outbox, durable timers table, multi-process.

## Commands

```bash
go test ./... -count=1
go run ./cmd/warden --workflows workflows --db warden.db
```

## Working agreements with the human

- Advisor-first unless asked to implement
- Don’t over-comment code; this file and README hold explanations
- Don’t commit unless asked
- One module; packages under `internal/`; `cmd/warden` is the only `package main`
- SQLite for MVP; Postgres later behind `EventStore`
- Keep `TODO.md` for deferred work; update **this file** when you make durable decisions or finish meaningful chunks of work
