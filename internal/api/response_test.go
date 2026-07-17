package api

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWriteJSONMarshalFailureIsLoggedAndSanitized(t *testing.T) {
	var logs bytes.Buffer
	s := &Server{logger: log.New(&logs, "", 0)}
	rec := httptest.NewRecorder()

	s.writeJSON(rec, http.StatusOK, make(chan int))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	response := rec.Body.String()
	if !strings.Contains(response, "internal server error") {
		t.Fatalf("response = %q, want sanitized message", response)
	}
	if strings.Contains(response, "unsupported type") {
		t.Fatalf("response leaked marshal detail: %q", response)
	}
	if got := logs.String(); !strings.Contains(got, "json: unsupported type: chan int") {
		t.Fatalf("log = %q, want marshal detail", got)
	}
}
