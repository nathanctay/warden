package api

import (
	"encoding/json"
	"time"

	"github.com/nathanctay/warden/internal/store"
)

type createCaseRequest struct {
	Workflow        string          `json:"workflow"`
	WorkflowVersion int             `json:"workflow_version"`
	Actor           string          `json:"actor"`
	Data            json.RawMessage `json:"data"`
}

type transitionRequest struct {
	To              string          `json:"to"`
	Actor           string          `json:"actor"`
	Reason          string          `json:"reason"`
	Data            json.RawMessage `json:"data"`
	ExpectedVersion int             `json:"expected_version"`
}

type caseResponse struct {
	ID              string          `json:"id"`
	Workflow        string          `json:"workflow"`
	WorkflowVersion int             `json:"workflow_version"`
	State           string          `json:"state"`
	Version         int             `json:"version"`
	Data            json.RawMessage `json:"data"`
	UpdatedAt       time.Time       `json:"updated_at"`
}

type eventResponse struct {
	ID              int64           `json:"id"`
	CaseID          string          `json:"case_id"`
	Workflow        string          `json:"workflow"`
	WorkflowVersion int             `json:"workflow_version"`
	FromState       string          `json:"from_state"`
	ToState         string          `json:"to_state"`
	Actor           string          `json:"actor"`
	Reason          string          `json:"reason"`
	Data            json.RawMessage `json:"data"`
	CreatedAt       time.Time       `json:"created_at"`
}

type pageResponse struct {
	Items      json.RawMessage `json:"items"`
	NextCursor string          `json:"next_cursor,omitempty"`
}

type errorResponse struct {
	Error string `json:"error"`
}

func caseToResponse(c store.Case) caseResponse {
	data := c.Data
	if len(data) == 0 {
		data = json.RawMessage("{}")
	}
	return caseResponse{
		ID:              c.ID,
		Workflow:        c.Workflow,
		WorkflowVersion: c.WorkflowVersion,
		State:           c.State,
		Version:         c.Version,
		Data:            data,
		UpdatedAt:       c.UpdatedAt,
	}
}

func eventToResponse(e store.Event) eventResponse {
	data := e.Data
	if len(data) == 0 {
		data = json.RawMessage("{}")
	}
	return eventResponse{
		ID:              e.ID,
		CaseID:          e.CaseID,
		Workflow:        e.Workflow,
		WorkflowVersion: e.WorkflowVersion,
		FromState:       e.FromState,
		ToState:         e.ToState,
		Actor:           e.Actor,
		Reason:          e.Reason,
		Data:            data,
		CreatedAt:       e.CreatedAt,
	}
}
