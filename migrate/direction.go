package migrate

// direction is the part of a migration a file, a file section or a step
// belongs to.
type direction uint8

const (
	// dirNone is no direction: a single file that holds both, or the preamble
	// of an annotated file, before its first section marker.
	dirNone direction = iota
	dirUp
	dirDown
)

// String returns "up", "down", or "" for dirNone: the word used in split file
// names and in error messages.
func (d direction) String() string {
	switch d {
	case dirUp:
		return "up"
	case dirDown:
		return "down"
	}
	return ""
}

// body returns the SQL of the step in direction d.
func (m Migration) body(d direction) string {
	if d == dirUp {
		return m.Up
	}
	return m.Down
}

// noTx reports whether the step in direction d opts out of its transaction.
func (m Migration) noTx(d direction) bool {
	if d == dirUp {
		return m.UpNoTx
	}
	return m.DownNoTx
}

// noTxField names the Migration field that holds the no-transaction flag of
// the step in direction d, for error messages.
func (d direction) noTxField() string {
	if d == dirUp {
		return "UpNoTx"
	}
	return "DownNoTx"
}

// file returns the source file of the step in direction d, set by Load.
func (m Migration) file(d direction) string {
	if d == dirUp {
		return m.upFile
	}
	return m.downFile
}
