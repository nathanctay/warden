package api

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/nathanctay/warden/internal/engine"
	"github.com/nathanctay/warden/internal/store"
)

const (
	defaultListLimit    = 50
	maxListLimit        = 100
	defaultHistoryLimit = 50
	maxHistoryLimit     = 100
	maxRequestBody      = 1 << 20 // 1 MiB
)

type Server struct {
	engine *engine.Engine
	store  store.EventStore
	mux    *http.ServeMux
}

func NewServer(eng *engine.Engine, st store.EventStore) *Server {
	s := &Server{engine: eng, store: st, mux: http.NewServeMux()}
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler {
	return s.mux
}

func (s *Server) routes() {
	s.mux.HandleFunc("POST /cases", s.handleCreateCase)
	s.mux.HandleFunc("GET /cases", s.handleListCases)
	s.mux.HandleFunc("GET /cases/{id}", s.handleGetCase)
	s.mux.HandleFunc("POST /cases/{id}/transition", s.handleTransition)
	s.mux.HandleFunc("GET /cases/{id}/history", s.handleHistory)
}

func (s *Server) handleCreateCase(w http.ResponseWriter, r *http.Request) {
	var req createCaseRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Workflow == "" || req.Actor == "" {
		writeError(w, http.StatusBadRequest, "workflow and actor are required")
		return
	}

	version := req.WorkflowVersion
	if version == 0 {
		v, err := s.engine.ActiveWorkflowVersion(req.Workflow)
		if err != nil {
			writeErr(w, err)
			return
		}
		version = v
	}

	c, err := s.engine.CreateCase(r.Context(), engine.CreateCaseInput{
		Workflow:        req.Workflow,
		WorkflowVersion: version,
		Actor:           req.Actor,
		Data:            req.Data,
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, caseToResponse(c))
}

func (s *Server) handleListCases(w http.ResponseWriter, r *http.Request) {
	limit, err := parseLimit(r.URL.Query().Get("limit"), defaultListLimit, maxListLimit)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	filter := store.ListFilter{
		Workflow: r.URL.Query().Get("workflow"),
		State:    r.URL.Query().Get("state"),
		Limit:    limit,
	}
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		updatedAt, id, err := decodeListCursor(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid cursor")
			return
		}
		filter.CursorUpdatedAt = updatedAt
		filter.CursorID = id
	}

	page, err := s.store.ListCases(r.Context(), filter)
	if err != nil {
		writeErr(w, err)
		return
	}

	items := make([]caseResponse, 0, len(page.Cases))
	for _, c := range page.Cases {
		items = append(items, caseToResponse(c))
	}
	writePage(w, items, encodeListCursor(page))
}

func (s *Server) handleGetCase(w http.ResponseWriter, r *http.Request) {
	c, err := s.store.GetCase(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, caseToResponse(c))
}

func (s *Server) handleTransition(w http.ResponseWriter, r *http.Request) {
	var req transitionRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.To == "" || req.Actor == "" || req.ExpectedVersion < 1 {
		writeError(w, http.StatusBadRequest, "to, actor, and expected_version are required")
		return
	}

	c, err := s.engine.Transition(r.Context(), engine.TransitionInput{
		CaseID:          r.PathValue("id"),
		To:              req.To,
		Actor:           req.Actor,
		Reason:          req.Reason,
		Data:            req.Data,
		ExpectedVersion: req.ExpectedVersion,
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, caseToResponse(c))
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	limit, err := parseLimit(r.URL.Query().Get("limit"), defaultHistoryLimit, maxHistoryLimit)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	filter := store.HistoryFilter{Limit: limit}
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		afterID, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || afterID < 0 {
			writeError(w, http.StatusBadRequest, "invalid cursor")
			return
		}
		filter.AfterID = afterID
	}

	page, err := s.store.History(r.Context(), r.PathValue("id"), filter)
	if err != nil {
		writeErr(w, err)
		return
	}

	items := make([]eventResponse, 0, len(page.Events))
	for _, e := range page.Events {
		items = append(items, eventToResponse(e))
	}
	next := ""
	if page.HasMore {
		next = strconv.FormatInt(page.NextAfterID, 10)
	}
	writePage(w, items, next)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return fmt.Errorf("request body too large")
		}
		return err
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return fmt.Errorf("multiple JSON values are not allowed")
		}
		return err
	}
	return nil
}

func parseLimit(raw string, def, max int) (int, error) {
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("limit must be a positive integer")
	}
	if n > max {
		return max, nil
	}
	return n, nil
}

func encodeListCursor(page store.ListPage) string {
	if !page.HasMore {
		return ""
	}
	raw := fmt.Sprintf("%d:%s", page.NextCursorUpdatedAt, page.NextCursorID)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeListCursor(raw string) (updatedAt int64, id string, err error) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return 0, "", err
	}
	updatedAtStr, id, ok := strings.Cut(string(b), ":")
	if !ok || id == "" {
		return 0, "", fmt.Errorf("invalid cursor")
	}
	updatedAt, err = strconv.ParseInt(updatedAtStr, 10, 64)
	if err != nil || updatedAt <= 0 {
		return 0, "", fmt.Errorf("invalid cursor")
	}
	return updatedAt, id, nil
}

func writePage(w http.ResponseWriter, items any, nextCursor string) {
	raw, err := json.Marshal(items)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pageResponse{Items: raw, NextCursor: nextCursor})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, errorResponse{Error: msg})
}
