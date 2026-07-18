package auth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

type ctxKey int

const principalKey ctxKey = 1

// ContextWithPrincipal attaches p to ctx.
func ContextWithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey, p)
}

// PrincipalFromContext returns the authenticated principal if present.
func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey).(Principal)
	return p, ok
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type meResponse struct {
	Username string   `json:"username"`
	Subject  string   `json:"subject"`
	Roles    []string `json:"roles"`
}

func meFromPrincipal(p Principal) meResponse {
	return meResponse{Username: p.Username, Subject: p.Subject, Roles: p.Roles}
}

type errorBody struct {
	Error string `json:"error"`
}

// Handler serves /auth/login, /auth/logout, /auth/me under a ServeMux-style tree.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /auth/login", s.handleLogin)
	mux.HandleFunc("POST /auth/logout", s.handleLogout)
	mux.HandleFunc("GET /auth/me", s.handleMe)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setNoStore(w)
		mux.ServeHTTP(w, r)
	})
}

// Middleware requires a valid session and attaches the principal.
func (s *Service) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setNoStore(w)
		raw, err := r.Cookie(CookieName)
		if err != nil || raw.Value == "" {
			writeAuthError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		p, err := s.Authenticate(r.Context(), raw.Value)
		if errors.Is(err, ErrUnauthorized) {
			clearSessionCookie(w)
			writeAuthError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if err != nil {
			writeAuthError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		next.ServeHTTP(w, r.WithContext(ContextWithPrincipal(r.Context(), p)))
	})
}

func (s *Service) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if err := decodeAuthJSON(w, r, &req); err != nil {
		writeAuthError(w, http.StatusBadRequest, "invalid request")
		return
	}
	result, err := s.Login(r.Context(), req.Username, req.Password, r.RemoteAddr)
	if err != nil {
		switch {
		case errors.Is(err, ErrThrottled):
			writeAuthError(w, http.StatusTooManyRequests, "too many requests")
		case errors.Is(err, ErrInvalidCredentials):
			writeAuthError(w, http.StatusUnauthorized, "invalid credentials")
		case errors.Is(err, ErrInvalid):
			writeAuthError(w, http.StatusUnauthorized, "invalid credentials")
		default:
			writeAuthError(w, http.StatusInternalServerError, "internal server error")
		}
		return
	}
	s.setSessionCookie(w, result.Token, result.ExpiresAt)
	writeJSON(w, http.StatusOK, meFromPrincipal(result.Principal))
}

func (s *Service) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(CookieName); err == nil && c.Value != "" {
		if err := s.Logout(r.Context(), c.Value); err != nil {
			writeAuthError(w, http.StatusInternalServerError, "internal server error")
			return
		}
	}
	clearSessionCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) handleMe(w http.ResponseWriter, r *http.Request) {
	raw, err := r.Cookie(CookieName)
	if err != nil || raw.Value == "" {
		writeAuthError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	p, err := s.Authenticate(r.Context(), raw.Value)
	if errors.Is(err, ErrUnauthorized) {
		clearSessionCookie(w)
		writeAuthError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if err != nil {
		writeAuthError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	writeJSON(w, http.StatusOK, meFromPrincipal(p))
}

func (s *Service) setSessionCookie(w http.ResponseWriter, token string, expires time.Time) {
	maxAge := int(expires.Sub(s.now().UTC()).Seconds())
	if maxAge < 0 {
		maxAge = 0
	}
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   false,
		Expires:  expires,
		MaxAge:   maxAge,
	})
}

func clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   false,
		Expires:  time.Unix(0, 0).UTC(),
		MaxAge:   -1,
	})
}

func setNoStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
}

func decodeAuthJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	ct := r.Header.Get("Content-Type")
	media, _, _ := strings.Cut(ct, ";")
	if strings.TrimSpace(strings.ToLower(media)) != "application/json" {
		return ErrInvalid
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return ErrInvalid
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		writeAuthError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
	_, _ = w.Write([]byte("\n"))
}

func writeAuthError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(errorBody{Error: msg})
}
