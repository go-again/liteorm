// Package sqlerr maps backend driver errors to liteorm's error sentinels. Each
// backend keeps a table from its driver's error code to a sentinel; the wrapped
// error matches the sentinel with errors.Is and still reaches the driver error
// with errors.As.
package sqlerr

import "fmt"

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
