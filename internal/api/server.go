package api

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/nathanctay/warden/internal/auth"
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
	logger *log.Logger
}

func NewServer(eng *engine.Engine, st store.EventStore, logger *log.Logger) *Server {
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	s := &Server{engine: eng, store: st, mux: http.NewServeMux(), logger: logger}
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
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		s.writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var req createCaseRequest
	if err := decodeJSON(w, r, &req); err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Workflow == "" {
		s.writeError(w, http.StatusBadRequest, "workflow is required")
		return
	}

	version := req.WorkflowVersion
	if version == 0 {
		v, err := s.engine.ActiveWorkflowVersion(req.Workflow)
		if err != nil {
			s.writeErr(w, err)
			return
		}
		version = v
	}

	c, err := s.engine.CreateCase(r.Context(), engine.CreateCaseInput{
		Workflow:        req.Workflow,
		WorkflowVersion: version,
		Caller: engine.Caller{
			Subject: principal.Subject,
			Roles:   principal.Roles,
		},
		Data: req.Data,
	})
	if err != nil {
		s.writeErr(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, caseToResponse(c))
}

func (s *Server) handleListCases(w http.ResponseWriter, r *http.Request) {
	if _, ok := auth.PrincipalFromContext(r.Context()); !ok {
		s.writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	limit, err := parseLimit(r.URL.Query().Get("limit"), defaultListLimit, maxListLimit)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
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
			s.writeError(w, http.StatusBadRequest, "invalid cursor")
			return
		}
		filter.CursorUpdatedAt = updatedAt
		filter.CursorID = id
	}

	page, err := s.store.ListCases(r.Context(), filter)
	if err != nil {
		s.writeErr(w, err)
		return
	}

	items := make([]caseResponse, 0, len(page.Cases))
	for _, c := range page.Cases {
		items = append(items, caseToResponse(c))
	}
	s.writePage(w, items, encodeListCursor(page))
}

func (s *Server) handleGetCase(w http.ResponseWriter, r *http.Request) {
	if _, ok := auth.PrincipalFromContext(r.Context()); !ok {
		s.writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	c, err := s.store.GetCase(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeErr(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, caseToResponse(c))
}

func (s *Server) handleTransition(w http.ResponseWriter, r *http.Request) {
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		s.writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var req transitionRequest
	if err := decodeJSON(w, r, &req); err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.To == "" || req.ExpectedVersion < 1 {
		s.writeError(w, http.StatusBadRequest, "to and expected_version are required")
		return
	}

	c, err := s.engine.Transition(r.Context(), engine.TransitionInput{
		CaseID: r.PathValue("id"),
		To:     req.To,
		Caller: engine.Caller{
			Subject: principal.Subject,
			Roles:   principal.Roles,
		},
		Reason:          req.Reason,
		Data:            req.Data,
		ExpectedVersion: req.ExpectedVersion,
	})
	if err != nil {
		s.writeErr(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, caseToResponse(c))
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	if _, ok := auth.PrincipalFromContext(r.Context()); !ok {
		s.writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	limit, err := parseLimit(r.URL.Query().Get("limit"), defaultHistoryLimit, maxHistoryLimit)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	filter := store.HistoryFilter{Limit: limit}
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		afterID, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || afterID < 0 {
			s.writeError(w, http.StatusBadRequest, "invalid cursor")
			return
		}
		filter.AfterID = afterID
	}

	page, err := s.store.History(r.Context(), r.PathValue("id"), filter)
	if err != nil {
		s.writeErr(w, err)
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
	s.writePage(w, items, next)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	ct := r.Header.Get("Content-Type")
	media, _, _ := strings.Cut(ct, ";")
	if strings.TrimSpace(strings.ToLower(media)) != "application/json" {
		return fmt.Errorf("Content-Type must be application/json")
	}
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
	if err != nil {
		return 0, "", fmt.Errorf("invalid cursor")
	}
	return updatedAt, id, nil
}

func (s *Server) writePage(w http.ResponseWriter, items any, nextCursor string) {
	raw, err := json.Marshal(items)
	if err != nil {
		s.writeErr(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, pageResponse{Items: raw, NextCursor: nextCursor})
}

func (s *Server) writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		s.logger.Printf("api: marshal response: %v", err)
		b = []byte(`{"error":"internal server error"}`)
		status = http.StatusInternalServerError
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(b)
	_, _ = w.Write([]byte("\n"))
}

func (s *Server) writeError(w http.ResponseWriter, status int, msg string) {
	s.writeJSON(w, status, errorResponse{Error: msg})
}
