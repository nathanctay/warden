package engine

import "errors"

var (
	ErrNotFound              = errors.New("engine: not found")
	ErrAlreadyExists         = errors.New("engine: already exists")
	ErrConflict              = errors.New("engine: conflict")
	ErrInvalid               = errors.New("engine: invalid argument")
	ErrForbidden             = errors.New("engine: forbidden")
	ErrDenied                = errors.New("engine: denied")
	ErrIllegalTransition     = errors.New("engine: illegal transition")
	ErrUnavailableDefinition = errors.New("engine: unavailable workflow definition")
	// ErrOperational is a guard/runtime failure. It does not unwrap to
	// underlying sentinel errors (e.g. store.ErrNotFound) so HTTP mapping
	// always treats it as an internal error.
	ErrOperational = errors.New("engine: operational error")
)

type operationalError struct {
	msg   string
	cause error
}

func (e *operationalError) Error() string {
	if e.cause == nil {
		return e.msg
	}
	return e.msg + ": " + e.cause.Error()
}

func (e *operationalError) Unwrap() error {
	return ErrOperational
}

func newOperationalError(msg string, cause error) error {
	return &operationalError{msg: msg, cause: cause}
}
