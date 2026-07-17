package api

import (
	"errors"
	"net/http"

	"github.com/nathanctay/warden/internal/engine"
	"github.com/nathanctay/warden/internal/store"
)

func httpStatus(err error) int {
	switch {
	case errors.Is(err, engine.ErrNotFound), errors.Is(err, store.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, engine.ErrAlreadyExists), errors.Is(err, store.ErrAlreadyExists),
		errors.Is(err, engine.ErrConflict), errors.Is(err, store.ErrConflict):
		return http.StatusConflict
	case errors.Is(err, engine.ErrForbidden), errors.Is(err, engine.ErrDenied):
		return http.StatusForbidden
	case errors.Is(err, engine.ErrInvalid), errors.Is(err, store.ErrInvalid),
		errors.Is(err, engine.ErrIllegalTransition):
		return http.StatusBadRequest
	case errors.Is(err, engine.ErrUnavailableDefinition), errors.Is(err, engine.ErrOperational):
		return http.StatusInternalServerError
	default:
		return http.StatusInternalServerError
	}
}

func (s *Server) writeErr(w http.ResponseWriter, err error) {
	status := httpStatus(err)
	if status >= 500 {
		s.logger.Printf("api: internal error: %v", err)
		s.writeError(w, status, "internal server error")
		return
	}
	s.writeError(w, status, err.Error())
}
