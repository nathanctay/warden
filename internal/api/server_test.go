package api_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nathanctay/warden/internal/api"
	"github.com/nathanctay/warden/internal/auth"
	"github.com/nathanctay/warden/internal/engine"
	"github.com/nathanctay/warden/internal/store"
	"github.com/nathanctay/warden/internal/ui"
)

func TestCreateTransitionHistory(t *testing.T) {
	h := newTestHandler(t)

	rec := httptest.NewRecorder()
	req := jsonRequest(http.MethodPost, "/cases",
		`{"workflow":"building_permit","data":{"applicant":"jane@example.com"}}`)
	req.Header.Set("X-Test-Actor", "applicant:jane")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", rec.Code, rec.Body.String())
	}

	var created struct {
		ID      string `json:"id"`
		State   string `json:"state"`
		Version int    `json:"version"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || created.State != "submitted" || created.Version != 1 {
		t.Fatalf("created: %+v", created)
	}

	rec = httptest.NewRecorder()
	req = jsonRequest(http.MethodPost, "/cases/"+created.ID+"/transition",
		`{"to":"under_review","expected_version":1}`)
	req.Header.Set("X-Test-Actor", "staff:tom")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("transition status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	req = jsonRequest(http.MethodPost, "/cases/"+created.ID+"/transition",
		`{"to":"approved","expected_version":2}`)
	req.Header.Set("X-Test-Actor", "applicant:jane")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("applicant approve status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	req = jsonRequest(http.MethodPost, "/cases/"+created.ID+"/transition",
		`{"to":"approved","expected_version":1}`)
	req.Header.Set("X-Test-Actor", "staff:tom")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale version status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/cases/"+created.ID+"/history?limit=10", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("history status=%d body=%s", rec.Code, rec.Body.String())
	}
	var hist struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &hist); err != nil {
		t.Fatal(err)
	}
	if len(hist.Items) != 2 {
		t.Fatalf("history len=%d, want 2", len(hist.Items))
	}
}

func TestTrailingJSONRejected(t *testing.T) {
	h := newTestHandler(t)
	rec := httptest.NewRecorder()
	req := jsonRequest(http.MethodPost, "/cases",
		`{"workflow":"building_permit"}{"x":1}`)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestRejectsMissingAndNonJSONContentType(t *testing.T) {
	for _, contentType := range []string{"", "text/plain"} {
		t.Run(contentType, func(t *testing.T) {
			h := newTestHandler(t)
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/cases", strings.NewReader(
				`{"workflow":"building_permit"}`,
			))
			if contentType != "" {
				req.Header.Set("Content-Type", contentType)
			}
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("Content-Type %q: status=%d body=%s", contentType, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestListCursorRoundTripAndFinalCursor(t *testing.T) {
	h := newTestHandler(t)
	createdIDs := make(map[string]bool)
	for i := 0; i < 3; i++ {
		createdIDs[createCase(t, h)] = true
	}

	first := getCasePage(t, h, "/cases?limit=2")
	if len(first.Items) != 2 || first.NextCursor == "" {
		t.Fatalf("first page = %+v, want two items and cursor", first)
	}
	allItems := append([]testCaseResponse(nil), first.Items...)
	seen := make(map[string]bool)
	for _, item := range first.Items {
		if !createdIDs[item.ID] {
			t.Fatalf("first page returned unknown case %q", item.ID)
		}
		if seen[item.ID] {
			t.Fatalf("first page duplicated case %q", item.ID)
		}
		seen[item.ID] = true
	}

	second := getCasePage(t, h, "/cases?limit=2&cursor="+url.QueryEscape(first.NextCursor))
	if len(second.Items) != 1 || second.NextCursor != "" {
		t.Fatalf("second page = %+v, want one item and final empty cursor", second)
	}
	allItems = append(allItems, second.Items...)
	for _, item := range second.Items {
		if !createdIDs[item.ID] {
			t.Fatalf("second page returned unknown case %q", item.ID)
		}
		if seen[item.ID] {
			t.Fatalf("pages duplicated case %q", item.ID)
		}
		seen[item.ID] = true
	}
	if len(allItems) != len(createdIDs) || len(seen) != len(createdIDs) {
		t.Fatalf("paginated IDs = %+v, want all %d created cases exactly once", allItems, len(createdIDs))
	}
	for id := range createdIDs {
		if !seen[id] {
			t.Fatalf("paginated results omitted created case %q", id)
		}
	}
}

func TestMalformedCursorsRejected(t *testing.T) {
	h := newTestHandler(t)
	caseID := createCase(t, h)
	listCursors := map[string]string{
		"invalid base64": "%%%",
		"malformed":      base64.RawURLEncoding.EncodeToString([]byte("missing-colon")),
		"missing id":     base64.RawURLEncoding.EncodeToString([]byte("123:")),
	}
	for name, cursor := range listCursors {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cases?cursor="+url.QueryEscape(cursor), nil))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
		})
	}
	t.Run("negative history", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cases/"+caseID+"/history?cursor=-1", nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
	})
}

func TestHistoryPaginationAndFinalCursor(t *testing.T) {
	h := newTestHandler(t)
	caseID := createCase(t, h)
	transitionCase(t, h, caseID, "under_review", "staff:tom", 1)
	transitionCase(t, h, caseID, "needs_correction", "staff:tom", 2)
	transitionCase(t, h, caseID, "under_review", "applicant:jane", 3)

	first := getHistoryPage(t, h, "/cases/"+caseID+"/history?limit=2")
	if len(first.Items) != 2 || first.NextCursor == "" {
		t.Fatalf("first history page = %+v", first)
	}
	if want := strconv.FormatInt(first.Items[len(first.Items)-1].ID, 10); first.NextCursor != want {
		t.Fatalf("first next_cursor = %q, want boundary event %q", first.NextCursor, want)
	}
	second := getHistoryPage(t, h, "/cases/"+caseID+"/history?limit=2&cursor="+first.NextCursor)
	if len(second.Items) != 2 || second.NextCursor != "" {
		t.Fatalf("second history page = %+v, want final empty cursor", second)
	}
	gotIDs := []int64{first.Items[0].ID, first.Items[1].ID, second.Items[0].ID, second.Items[1].ID}
	if wantIDs := []int64{1, 2, 3, 4}; !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("history IDs = %v, want exact ordered IDs %v", gotIDs, wantIDs)
	}
}

func TestRequestBodyLargerThanOneMiBRejected(t *testing.T) {
	h := newTestHandler(t)
	body := `{"workflow":"building_permit","data":{"padding":"` +
		strings.Repeat("x", (1<<20)+1) + `"}}`
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, jsonRequest(http.MethodPost, "/cases", body))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "request body too large") {
		t.Fatalf("body=%q, want size error", rec.Body.String())
	}
}

func TestGetMissingCase(t *testing.T) {
	h := newTestHandler(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/cases/missing", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status=%d", rec.Code)
	}
}

func TestInternalErrorIsSanitizedAndLogged(t *testing.T) {
	var logs bytes.Buffer
	h := withTestPrincipal(api.NewServer(nil, failingEventStore{err: errors.New("backend detail 8472")}, log.New(&logs, "", 0)).Handler())
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/cases/case-1", nil)

	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var response map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode JSON 500: %v", err)
	}
	if len(response) != 1 || response["error"] != "internal server error" {
		t.Fatalf("response = %#v, want exact sanitized error field", response)
	}
	if strings.Contains(rec.Body.String(), "backend detail 8472") {
		t.Fatalf("response leaked internal detail: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "internal server error") {
		t.Fatalf("response body = %q, want sanitized message", rec.Body.String())
	}
	if got := logs.String(); !strings.Contains(got, "backend detail 8472") {
		t.Fatalf("injected log = %q, want internal detail", got)
	}
}

type testCaseResponse struct {
	ID string `json:"id"`
}

type testCasePage struct {
	Items      []testCaseResponse `json:"items"`
	NextCursor string             `json:"next_cursor"`
}

type testEventResponse struct {
	ID int64 `json:"id"`
}

type testHistoryPage struct {
	Items      []testEventResponse `json:"items"`
	NextCursor string              `json:"next_cursor"`
}

func TestNilLoggerDoesNotUsePackageGlobalLogger(t *testing.T) {
	var globalLogs bytes.Buffer
	previousOutput := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&globalLogs)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousOutput)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})

	h := withTestPrincipal(api.NewServer(nil, failingEventStore{err: errors.New("backend unavailable")}, nil).Handler())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cases/case-1", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if got := globalLogs.String(); got != "" {
		t.Fatalf("package-global logger output = %q, want none", got)
	}
}

type failingEventStore struct {
	err error
}

func (s failingEventStore) CreateCase(context.Context, store.Case, store.Event) (store.Case, error) {
	return store.Case{}, s.err
}

func (s failingEventStore) AppendTransition(context.Context, string, int, store.Event) (store.Case, error) {
	return store.Case{}, s.err
}

func (s failingEventStore) GetCase(context.Context, string) (store.Case, error) {
	return store.Case{}, s.err
}

func (s failingEventStore) ListCases(context.Context, store.ListFilter) (store.ListPage, error) {
	return store.ListPage{}, s.err
}

func (s failingEventStore) History(context.Context, string, store.HistoryFilter) (store.HistoryPage, error) {
	return store.HistoryPage{}, s.err
}

func jsonRequest(method, path, body string) *http.Request {
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func createCase(t *testing.T, h http.Handler) string {
	t.Helper()
	rec := httptest.NewRecorder()
	req := jsonRequest(http.MethodPost, "/cases", `{"workflow":"building_permit"}`)
	req.Header.Set("X-Test-Actor", "applicant:jane")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", rec.Code, rec.Body.String())
	}
	var created testCaseResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	return created.ID
}

func transitionCase(t *testing.T, h http.Handler, caseID, to, actor string, version int) {
	t.Helper()
	rec := httptest.NewRecorder()
	body := fmt.Sprintf(`{"to":%q,"expected_version":%d}`, to, version)
	req := jsonRequest(http.MethodPost, "/cases/"+caseID+"/transition", body)
	req.Header.Set("X-Test-Actor", actor)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("transition to %q status=%d body=%s", to, rec.Code, rec.Body.String())
	}
}

func getCasePage(t *testing.T, h http.Handler, path string) testCasePage {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s status=%d body=%s", path, rec.Code, rec.Body.String())
	}
	var page testCasePage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	return page
}

func getHistoryPage(t *testing.T, h http.Handler, path string) testHistoryPage {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s status=%d body=%s", path, rec.Code, rec.Body.String())
	}
	var page testHistoryPage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	return page
}

func TestMountedUILeavesCasesAsJSON(t *testing.T) {
	h := ui.Mount(newTestHandler(t))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cases", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/cases status=%d body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("/cases Content-Type=%q", ct)
	}
	if strings.Contains(rec.Body.String(), "<html") {
		t.Fatal("/cases returned HTML")
	}

	// Trailing slash must still hit the API mux (not the HTML viewer).
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cases/", nil))
	if strings.Contains(rec.Body.String(), "Case viewer") || strings.Contains(strings.ToLower(rec.Body.String()), "<!doctype html") {
		t.Fatalf("/cases/ returned HTML viewer: %s", rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Case viewer") {
		t.Fatalf("viewer / status=%d", rec.Code)
	}
}

func TestBodyActorRejected(t *testing.T) {
	h := newTestHandler(t)
	rec := httptest.NewRecorder()
	req := jsonRequest(http.MethodPost, "/cases",
		`{"workflow":"building_permit","actor":"applicant:jane"}`)
	req.Header.Set("X-Test-Actor", "applicant:jane")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s, want 400 for unknown actor field", rec.Code, rec.Body.String())
	}
}

func TestMissingPrincipalUnauthorized(t *testing.T) {
	h := newRawAPIHandler(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cases", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d, want 401", rec.Code)
	}
}

func newTestHandler(t *testing.T) http.Handler {
	t.Helper()
	return withTestPrincipal(newRawAPIHandler(t))
}

func newRawAPIHandler(t *testing.T) http.Handler {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "warden.db"), filepath.Join("..", "..", "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	defs, err := engine.LoadDir(filepath.Join("..", "..", "workflows"))
	if err != nil {
		t.Fatal(err)
	}
	eng, err := engine.New(st, defs, engine.DemoGuards(), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return api.NewServer(eng, st, nil).Handler()
}

// withTestPrincipal injects an auth principal from X-Test-Actor (default applicant:jane).
// Header value is legacy role:id shorthand for tests.
func withTestPrincipal(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := r.Header.Get("X-Test-Actor")
		if raw == "" {
			raw = "applicant:jane"
		}
		role, subject, ok := strings.Cut(raw, ":")
		if !ok {
			http.Error(w, "bad X-Test-Actor", http.StatusInternalServerError)
			return
		}
		ctx := auth.ContextWithPrincipal(r.Context(), auth.Principal{
			UserID:   "test-user",
			Username: "test",
			Subject:  subject,
			Roles:    []string{role},
		})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
