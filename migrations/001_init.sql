CREATE TABLE IF NOT EXISTS cases (
    id               TEXT PRIMARY KEY,
    workflow         TEXT NOT NULL,
    workflow_version INTEGER NOT NULL,
    state            TEXT NOT NULL,
    version          INTEGER NOT NULL,
    data             TEXT NOT NULL DEFAULT '{}',
    updated_at       INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS events (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    case_id          TEXT NOT NULL REFERENCES cases(id),
    workflow         TEXT NOT NULL,
    workflow_version INTEGER NOT NULL,
    from_state       TEXT NOT NULL DEFAULT '',
    to_state         TEXT NOT NULL,
    actor            TEXT NOT NULL,
    reason           TEXT NOT NULL DEFAULT '',
    data             TEXT NOT NULL DEFAULT '{}',
    created_at       INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS events_case_id_idx ON events(case_id);
CREATE INDEX IF NOT EXISTS cases_workflow_state_idx ON cases(workflow, state);
CREATE INDEX IF NOT EXISTS cases_state_updated_at_idx ON cases(state, updated_at);

CREATE TRIGGER IF NOT EXISTS events_no_update BEFORE UPDATE ON events
BEGIN
    SELECT RAISE(ABORT, 'events are immutable');
END;

CREATE TRIGGER IF NOT EXISTS events_no_delete BEFORE DELETE ON events
BEGIN
    SELECT RAISE(ABORT, 'events are immutable');
END;
