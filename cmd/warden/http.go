package main

import (
	"net/http"

	"github.com/nathanctay/warden/internal/auth"
	"github.com/nathanctay/warden/internal/ui"
)

// composeHandler mounts auth, authenticated API, and the UI, then wraps with CSRF protection.
func composeHandler(authSvc *auth.Service, api http.Handler) http.Handler {
	authH := authSvc.Handler()
	casesH := authSvc.Middleware(api)
	mux := http.NewServeMux()
	mux.Handle("/auth/", authH)
	mux.Handle("/auth", authH)
	mux.Handle("/cases", casesH)
	mux.Handle("/cases/", casesH)
	mux.Handle("/", ui.Handler())
	return http.NewCrossOriginProtection().Handler(mux)
}
