// Package sqlerr maps backend driver errors to liteorm's error sentinels. Each
// backend keeps a table from its driver's error code to a sentinel; the wrapped
// error matches the sentinel with errors.Is and still reaches the driver error
// with errors.As.
package sqlerr

import (
	"fmt"
	"slices"
	"strings"

	liteorm "liteorm.org"
)

// Wrap returns err classified under sentinel: errors.Is matches sentinel,
// errors.As still reaches the driver error, and the message is the sentinel's
// followed by err's.
func Wrap(sentinel, err error) error {
	return fmt.Errorf("%w: %w", sentinel, err)
}

// Classify wraps err under the sentinel table maps code to, and returns err
// unchanged when code has no entry.
func Classify[K comparable](table map[K]error, code K, err error) error {
	if sentinel, ok := table[code]; ok {
		return Wrap(sentinel, err)
	}
	return err
}

// WithViolation returns err with v, what the database said about the constraint, for
// liteorm.ViolationOf to find. The message and the chain of err stay as they are. It
// returns err itself when v is empty, and when err is no constraint violation.
func WithViolation(err error, v liteorm.Violation) error {
	if v.Table == "" && v.Constraint == "" && len(v.Columns) == 0 {
		return err
	}
	if _, ok := liteorm.ViolationOf(err); !ok {
		return err
	}
	return &violation{err: err, v: v}
}

// violation is an error of a constraint with what the database said about it.
type violation struct {
	err error
	v   liteorm.Violation
}

func (e *violation) Error() string                { return e.err.Error() }
func (e *violation) Unwrap() error                { return e.err }
func (e *violation) Violation() liteorm.Violation { return e.v }

// Between returns what stands between the prefix and the suffix of s, and false when s
// has neither or it is empty.
func Between(s, prefix, suffix string) (string, bool) {
	s, starts := strings.CutPrefix(s, prefix)
	s, ends := strings.CutSuffix(s, suffix)
	return s, starts && ends && s != ""
}

// Qualified splits a qualified name of n parts, which a message writes without quoting
// them, and returns the last two. It returns empty names when s has another number of
// parts: a dot is in one of the names then, and s doesn't say in which.
func Qualified(s string, n int) (qualifier, name string) {
	parts := strings.Split(s, ".")
	if len(parts) != n || n < 2 || slices.Contains(parts, "") {
		return "", ""
	}
	return parts[n-2], parts[n-1]
}
