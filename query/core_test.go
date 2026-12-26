package query

import (
	"reflect"

	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// The tests read a model's table, and what a builder makes of its clauses, by these names.

func tableName[T any]() string { return scan.TableNameOf(reflect.TypeFor[T]()) }

func (b *SelectBuilder[T]) buildSQL() (string, []any, error) { return b.core.buildSQL() }
func (u *UpdateBuilder[T]) resolved() (sqlgen.Update, error) { return u.core.resolved() }
func (b *DeleteBuilder[T]) resolved() (sqlgen.Delete, error) { return b.core.resolved() }
