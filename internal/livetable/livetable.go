// Package livetable gives the code generator what orm knows of a live table and of a model for
// it beyond its exported API. orm's init sets the functions.
package livetable

import (
	"context"
	"reflect"

	liteorm "liteorm.org"
	"liteorm.org/internal/scan"
)

// Index is an index of a live table, without the one of the primary key.
type Index struct {
	Name    string
	Columns []string // the key columns, or an expression in parentheses
	Desc    []bool   // the key columns in descending order
	// Nulls is the option of a tag for the place of NULLs in each key column,
	// scan.IndexOptNullsFirst or scan.IndexOptNullsLast, and "" on a database with one place.
	Nulls  []scan.IndexOptKey
	Prefix []int // the prefix length of each key column, 0 for the whole column
	Unique bool
	Where  string // its predicate, "" for none
	// Constraint tells an index that backs a UNIQUE constraint.
	Constraint bool
	// Unlike says what the index has that no index of a model can, "" for nothing.
	Unlike string
}

// Column is a column as a model declares it.
type Column struct {
	Type          string // the type AutoMigrate would give it
	AutoIncrement bool
}

// Fit is how a model fits a live table.
type Fit struct {
	Columns map[string]Column // by name
	// Differ says, by its name in lower case, why an index of the model isn't the one that the
	// table has in its place, for a comment.
	Differ map[string]string
}

var (
	// Indexes lists the indexes of a table, by name.
	Indexes func(ctx context.Context, sess liteorm.Session, table string) ([]Index, error)
	// Compare returns how the struct type model fits table, where its indexes are to have the
	// names of indexes. The error problem says that it is no model.
	Compare func(ctx context.Context, sess liteorm.Session, model reflect.Type, table string, indexes []string) (fit Fit, problem, err error)
)
