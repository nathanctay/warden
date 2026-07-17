package engine

import (
	"context"
	"fmt"
)

// ApplySLABreach attempts a version-fenced declarative SLA transition.
//
//   - nil: stale (state/version/target mismatch) or successful transition
//   - ErrNotFound: missing case (treat as complete)
//   - ErrConflict: concurrent transition (treat as complete)
//   - other engine sentinels: classify as permanent or retry
func (e *Engine) ApplySLABreach(ctx context.Context, caseID, state string, version int, target string) error {
	if err := validateCaseID(caseID); err != nil {
		return fmt.Errorf("engine: sla breach case: %w", err)
	}
	if err := validateStateName(state); err != nil {
		return fmt.Errorf("engine: sla breach state: %w", err)
	}
	if err := validateStateName(target); err != nil {
		return fmt.Errorf("engine: sla breach target: %w", err)
	}
	if version < 1 {
		return fmt.Errorf("engine: sla breach: %w", ErrInvalid)
	}
	current, err := e.store.GetCase(ctx, caseID)
	if err != nil {
		return mapStoreErr(err, "get case")
	}
	if current.State != state || current.Version != version {
		return nil
	}
	spec, err := e.ResolveSLA(current)
	if err != nil {
		return err
	}
	if spec == nil || spec.Target != target {
		return fmt.Errorf("engine: sla breach target %q does not match pinned SLA: %w", target, ErrInvalid)
	}
	_, err = e.Transition(ctx, TransitionInput{
		CaseID:          caseID,
		To:              target,
		Actor:           SystemSchedulerActor,
		Reason:          "sla_breach",
		ExpectedVersion: version,
	})
	return err
}
