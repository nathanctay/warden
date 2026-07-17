package main

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/nathanctay/warden/internal/engine"
	"github.com/nathanctay/warden/internal/scheduler"
	"github.com/nathanctay/warden/internal/store"
)

type slaReconciler struct {
	sched  *scheduler.Scheduler
	logger *log.Logger
}

func (r *slaReconciler) ReconcileCommitted(c store.Case, spec *engine.SLASpec) {
	if spec == nil {
		r.sched.Cancel(c.ID)
		return
	}
	err := r.sched.Arm(scheduler.Timer{
		CaseID:      c.ID,
		State:       c.State,
		CaseVersion: c.Version,
		EnteredAt:   c.UpdatedAt,
		Deadline:    c.UpdatedAt.Add(spec.Duration),
		Target:      spec.Target,
	})
	if err != nil && !errors.Is(err, scheduler.ErrStopped) {
		if r.logger != nil {
			r.logger.Printf("warden: reconcile arm case=%s: %v", c.ID, err)
		}
	}
}

func breachOutcome(eng *engine.Engine) scheduler.Handler {
	return func(ctx context.Context, t scheduler.Timer) scheduler.Result {
		if eng == nil {
			return scheduler.Retry(errors.New("engine not ready"))
		}
		err := eng.ApplySLABreach(ctx, t.CaseID, t.State, t.CaseVersion, t.Target)
		return classifyBreach(err)
	}
}

func classifyBreach(err error) scheduler.Result {
	if err == nil {
		return scheduler.Done()
	}
	switch {
	case errors.Is(err, engine.ErrNotFound),
		errors.Is(err, engine.ErrConflict):
		return scheduler.Done()
	case errors.Is(err, engine.ErrForbidden),
		errors.Is(err, engine.ErrInvalid),
		errors.Is(err, engine.ErrUnavailableDefinition),
		errors.Is(err, engine.ErrIllegalTransition),
		errors.Is(err, engine.ErrDenied):
		return scheduler.Permanent(err)
	default:
		return scheduler.Retry(err)
	}
}

func rebuildSLATimers(ctx context.Context, st store.EventStore, eng *engine.Engine, sched *scheduler.Scheduler) error {
	return rebuildSLATimersPaged(ctx, st, eng, sched, store.MaxPageSize)
}

func rebuildSLATimersPaged(ctx context.Context, st store.EventStore, eng *engine.Engine, sched *scheduler.Scheduler, pageLimit int) error {
	if pageLimit <= 0 {
		return fmt.Errorf("page limit: %w", store.ErrInvalid)
	}
	var cursorUpdatedAt int64
	var cursorID string
	for {
		page, err := st.ListCases(ctx, store.ListFilter{
			Limit:           pageLimit,
			CursorUpdatedAt: cursorUpdatedAt,
			CursorID:        cursorID,
		})
		if err != nil {
			return fmt.Errorf("list cases: %w", err)
		}
		for _, c := range page.Cases {
			spec, err := eng.ResolveSLA(c)
			if err != nil {
				return fmt.Errorf("resolve SLA for case %s: %w", c.ID, err)
			}
			if spec == nil {
				continue
			}
			if err := sched.Arm(scheduler.Timer{
				CaseID:      c.ID,
				State:       c.State,
				CaseVersion: c.Version,
				EnteredAt:   c.UpdatedAt,
				Deadline:    c.UpdatedAt.Add(spec.Duration),
				Target:      spec.Target,
			}); err != nil {
				return fmt.Errorf("arm case %s: %w", c.ID, err)
			}
		}
		if !page.HasMore {
			return nil
		}
		cursorUpdatedAt = page.NextCursorUpdatedAt
		cursorID = page.NextCursorID
	}
}
