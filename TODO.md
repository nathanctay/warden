# TODO

Deferred work — not blocking the completed MVP / SLA slice.

## Stretch roadmap

- [ ] Second example workflow (business license) to prove genericity
- [ ] PostgreSQL store driver (same `EventStore` interface as SQLite)
  - [ ] `postgres.go` implementing `EventStore`
  - [ ] Dialect-specific migrations or a migrator that supports both drivers
- [x] Richer roles (multi-role principals; see AGENTCONTEXT)
  - [x] `user_roles` table + subject; migrate with collision fail; preserve sessions
  - [x] Engine `authorize` + audit actor (`R:subject` / `user:subject`); GuardContext
  - [x] Auth principal reload roles; `user add --subject --roles`; no `--actor` alias
  - [ ] Defer: `requires_any_role` in YAML
- [x] Case viewer UI (read-only v1): list, detail, history timeline — see AGENTCONTEXT
  - [ ] Later: demo create/transition behind `--enable-demo-actions` (UI-only; not API security)
- [ ] Tamper-evident event log (hash-chained events)
- [ ] General `on_enter` actions / durable outbox
- [x] Real authentication (approved design in AGENTCONTEXT)
  - [x] Loopback-only listen; remove `--allow-insecure-remote`
  - [x] `internal/auth` + `store` Repository impl + `migrations/004_auth.sql`
  - [x] Argon2id (PHC, caps, concurrency bound) + sessions/throttle/CSRF
  - [x] Remove body `actor`; principal from context
  - [x] `warden user add` + viewer login gate (clear DOM on 401/logout; no write UI)
  - [x] Auth polish: ErrNotFound vs ops errors, throttle admit, reject `system` HTTP actors, shared `internal/actor`, logout/cookie clock fixes
- [ ] Field-level / role-gated data mutation in a new workflow version (v3+), with explicit object-patch semantics; asserted roles are not a security boundary before real authentication

## Scheduler polish

- [x] Heap-based SLA dispatcher (version-fenced declarative breach)
- [x] Allow `sla_hours` / `on_sla_breach` in YAML
- [ ] Durable timers table (today: in-memory + restart rebuild)
- [ ] Multi-process / leader election for scheduling
- [x] Document the handler→`Stop` self-deadlock contract (handlers must not synchronously call `Stop`)
- [x] Queue-saturation lag / rate-limited warning without dropping timers
- [x] Injected operational logger in engine/scheduler/API/cmd

## Store polish

- [x] Structured version-mismatch vs from-state-mismatch conflicts with `errors.Is(ErrConflict)` compatibility
- [x] Record and verify exact-byte migration checksums, including legacy trust-on-first-upgrade backfill
- [x] ListCases filter/cursor indexes with query-plan and pagination checks
- [x] Keep birth-event `from_state == ""`; state IDs are nonblank and NULL adds migration/domain complexity without current benefit
- [x] Replace mutable `SQLiteStore.Now` with construction-time `OpenWithOptions` clock injection

## API / cmd polish

- [ ] OpenAPI / richer validation messages
- [x] API/cmd integration gaps: cursor round-trips and invalid cursors, history pagination, oversized bodies, sanitized operational 500s, bind failure, and graceful shutdown
