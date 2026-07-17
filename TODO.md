# TODO

Deferred work — not blocking the current MVP.

## Store

- [ ] Split `ErrConflict` into version-mismatch vs from-state-mismatch (or a structured conflict error)
- [ ] Record a checksum of each applied migration file to detect silent edits
- [ ] ListCases still sorts/filters in ways that can scan large tables under some filter+cursor combos; add covering indexes / plan checks if load grows (`002_list_index.sql` covers bare `ORDER BY updated_at, id`)
- [ ] Consider `from_state NULL` instead of `''` for birth events if we outgrow the Go `string` convenience

## API / auth

- [ ] Real authentication (replace trust-the-caller `actor`)
- [ ] Field-level / role-gated data mutation policy if guards need trusted facts again
- [ ] OpenAPI / richer validation messages
- [ ] API test gaps (not a coverage gate): list cursor page-two round-trip, invalid cursors, history pagination, MaxBytesReader / oversized body, operational error → sanitized 500, cmd/warden graceful shutdown

## Scheduler (stretch)

- [x] Heap-based SLA dispatcher (version-fenced declarative breach)
- [x] Allow `sla_hours` / `on_sla_breach` in YAML
- [ ] General `on_enter` actions / durable outbox (deferred)

## Postgres (stretch)

- [ ] `postgres.go` implementing the same `EventStore` interface
- [ ] Dialect-specific migrations or a migrator that supports both drivers
