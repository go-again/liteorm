// Package unsupported holds the sentinel behind liteorm.ErrUnsupported and the
// helper every package uses to make a "this backend or dialect cannot do that"
// error match it, so the sentinel lives in one place for the core module and
// the backend modules alike.
package unsupported

import (
	"errors"
	"fmt"
)

// Err is the sentinel re-exported as liteorm.ErrUnsupported. It wraps the
// standard library's errors.ErrUnsupported, so errors.Is matches either.
var Err = fmt.Errorf("liteorm: %w", errors.ErrUnsupported)

// Mark returns an error with err's message that matches both err and Err under
// errors.Is and errors.As. The message is not changed: the caller's text
// already names the dialect or backend and the missing feature.
func Mark(err error) error { return &marked{err: err} }

type marked struct{ err error }

func (m *marked) Error() string   { return m.err.Error() }
func (m *marked) Unwrap() []error { return []error{m.err, Err} }
