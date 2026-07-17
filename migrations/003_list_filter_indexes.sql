CREATE INDEX IF NOT EXISTS cases_workflow_updated_at_id_idx
    ON cases(workflow, updated_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS cases_state_updated_at_id_idx
    ON cases(state, updated_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS cases_workflow_state_updated_at_id_idx
    ON cases(workflow, state, updated_at DESC, id DESC);
