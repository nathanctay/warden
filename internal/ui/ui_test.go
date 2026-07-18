package ui_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nathanctay/warden/internal/ui"
)

func TestIndexHTML(t *testing.T) {
	h := ui.Handler()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	ct := rec.Header().Get("Content-Type")
	if !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("Content-Type=%q, want text/html", ct)
	}
	if rec.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("Cache-Control=%q, want no-cache", rec.Header().Get("Cache-Control"))
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Case viewer") || !strings.Contains(body, "Sign in") {
		t.Fatalf("index missing brand/login text: %s", body)
	}
	if !strings.Contains(body, `/assets/app.css`) || !strings.Contains(body, `/assets/app.js`) {
		t.Fatalf("index missing asset links: %s", body)
	}
	assertSecurityHeaders(t, rec.Header())
}

func TestIndexHead(t *testing.T) {
	h := ui.Handler()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodHead, "/", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("HEAD body should be empty, got %d bytes", rec.Body.Len())
	}
}

func TestIndexMethodNotAllowed(t *testing.T) {
	h := ui.Handler()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status=%d, want 405", rec.Code)
	}
	assertSecurityHeaders(t, rec.Header())
}

func TestAssets(t *testing.T) {
	h := ui.Handler()
	tests := []struct {
		path        string
		contentType string
		needle      string
	}{
		{"/assets/app.css", "text/css", "--ink"},
		{"/assets/app.js", "text/javascript", "PAGE_LIMIT"},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			ct := rec.Header().Get("Content-Type")
			if !strings.Contains(ct, tt.contentType) {
				t.Fatalf("Content-Type=%q, want substring %q", ct, tt.contentType)
			}
			if rec.Header().Get("Cache-Control") != "no-cache" {
				t.Fatalf("Cache-Control=%q", rec.Header().Get("Cache-Control"))
			}
			if !strings.Contains(rec.Body.String(), tt.needle) {
				t.Fatalf("body missing %q", tt.needle)
			}
			assertSecurityHeaders(t, rec.Header())
		})
	}
}

func TestUnknownAssetIs404NotIndex(t *testing.T) {
	h := ui.Handler()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/assets/missing.js", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status=%d, want 404", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "Case viewer") || strings.Contains(strings.ToLower(body), "<!doctype html") {
		t.Fatalf("404 should not return index.html: %s", body)
	}
	assertSecurityHeaders(t, rec.Header())
}

func TestAssetDirectoryRejected(t *testing.T) {
	h := ui.Handler()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/assets/", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status=%d, want 404", rec.Code)
	}
}

func TestUnknownPathIs404(t *testing.T) {
	h := ui.Handler()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/nope", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status=%d, want 404", rec.Code)
	}
	assertSecurityHeaders(t, rec.Header())
}

func TestIndexHTMLNotServedAtIndexPath(t *testing.T) {
	h := ui.Handler()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/index.html", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status=%d, want 404 for /index.html", rec.Code)
	}
}

func TestMountKeepsAPIJSON(t *testing.T) {
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"path":"`+r.URL.Path+`"}`)
	})
	h := ui.Mount(api)

	for _, path := range []string{"/cases", "/cases/", "/cases/abc", "/cases/abc/history"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d", path, rec.Code)
		}
		ct := rec.Header().Get("Content-Type")
		if !strings.HasPrefix(ct, "application/json") {
			t.Fatalf("%s Content-Type=%q, want application/json", path, ct)
		}
		if strings.Contains(rec.Body.String(), "<html") {
			t.Fatalf("%s returned HTML", path)
		}
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Case viewer") {
		t.Fatalf("UI / not served: status=%d", rec.Code)
	}
}

func assertSecurityHeaders(t *testing.T, h http.Header) {
	t.Helper()
	if h.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("X-Content-Type-Options=%q", h.Get("X-Content-Type-Options"))
	}
	csp := h.Get("Content-Security-Policy")
	for _, part := range []string{"default-src 'self'", "script-src 'self'", "style-src 'self'", "connect-src 'self'"} {
		if !strings.Contains(csp, part) {
			t.Fatalf("CSP missing %q: %s", part, csp)
		}
	}
	if strings.Contains(csp, "unsafe-inline") {
		t.Fatalf("CSP should not allow unsafe-inline: %s", csp)
	}
}
