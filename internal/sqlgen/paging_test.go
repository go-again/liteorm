package sqlgen

import (
	"strings"
	"testing"

	"liteorm.org/dialect"
)

// The paging tail per dialect: an offset with no limit, a zero limit, and the
// order an OFFSET…FETCH dialect supplies when none is given.
func TestPagingTail(t *testing.T) {
	plain := Select{Table: "t", Columns: []Column{{Name: "id"}}}
	offsetOnly := plain
	offsetOnly.Offset, offsetOnly.HasOffset = 3, true
	limitZero := plain
	limitZero.Limit, limitZero.HasLimit = 0, true
	limitZeroOffset := limitZero
	limitZeroOffset.Offset, limitZeroOffset.HasOffset = 2, true
	distinct := plain
	distinct.Distinct, distinct.Limit, distinct.HasLimit = true, 2, true
	union := plain
	union.Union = []CompoundTerm{{Select: Select{Table: "u", Columns: []Column{{Name: "id"}}}}}
	union.Limit, union.HasLimit = 2, true
	ordered := distinct
	ordered.OrderBy = []string{`"id" DESC`}

	cases := []struct {
		name string
		sel  Select
		d    dialect.Dialect
		tail string
	}{
		{"offset only, sqlite", offsetOnly, SQLite, ` FROM "t" LIMIT 9223372036854775807 OFFSET 3`},
		{"offset only, mysql", offsetOnly, MySQL, " FROM `t` LIMIT 9223372036854775807 OFFSET 3"},
		{"offset only, postgres", offsetOnly, Postgres, ` FROM "t" OFFSET 3`},
		{"offset only, mssql", offsetOnly, MSSQL, ` FROM [t] ORDER BY (SELECT NULL) OFFSET 3 ROWS`},
		{"limit 0, sqlite", limitZero, SQLite, ` FROM "t" LIMIT 0`},
		{"limit 0, postgres", limitZero, Postgres, ` FROM "t" LIMIT 0`},
		{"limit 0, mssql", limitZero, MSSQL, ` FROM [t] ORDER BY (SELECT NULL) OFFSET 9223372036854775807 ROWS`},
		{"limit 0 offset 2, mssql", limitZeroOffset, MSSQL, ` FROM [t] ORDER BY (SELECT NULL) OFFSET 9223372036854775807 ROWS`},
		{"limit 0 offset 2, mysql", limitZeroOffset, MySQL, " FROM `t` LIMIT 0 OFFSET 2"},
		{"distinct limit, mssql", distinct, MSSQL, ` FROM [t] ORDER BY 1 OFFSET 0 ROWS FETCH NEXT 2 ROWS ONLY`},
		{"union limit, mssql", union, MSSQL, ` FROM [u] ORDER BY 1 OFFSET 0 ROWS FETCH NEXT 2 ROWS ONLY`},
		{"distinct with an order, mssql", ordered, MSSQL, ` FROM [t] ORDER BY "id" DESC OFFSET 0 ROWS FETCH NEXT 2 ROWS ONLY`},
		{"distinct limit, sqlite", distinct, SQLite, ` FROM "t" LIMIT 2`},
	}
	for _, c := range cases {
		q, _, err := c.sel.Build(c.d)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !strings.HasSuffix(q, c.tail) {
			t.Errorf("%s:\n got %s\nwant suffix %s", c.name, q, c.tail)
		}
	}
}

// A conflict target limited to the live rows of a soft-delete table: the
// target's WHERE on an ON CONFLICT dialect, a term of the MERGE match on SQL
// Server, nothing on MySQL.
func TestConflictSoftDeleteColumn(t *testing.T) {
	ins := Insert{
		Table:   "members",
		Columns: []string{"email", "name", "deleted_at"},
		Rows:    [][]any{{"a@x", "n", nil}},
		OnConflict: &Conflict{
			Columns: []string{"email"}, Update: []string{"name"}, SoftDeleteColumn: "deleted_at",
		},
	}
	nothing := ins
	nothing.OnConflict = &Conflict{Columns: []string{"email"}, Action: ConflictDoNothing, SoftDeleteColumn: "deleted_at"}
	cases := []struct {
		name string
		ins  Insert
		d    dialect.Dialect
		want string
	}{
		{"sqlite", ins, SQLite, ` ON CONFLICT ("email") WHERE "deleted_at" IS NULL DO UPDATE SET "name" = EXCLUDED."name"`},
		{"postgres", ins, Postgres, ` ON CONFLICT ("email") WHERE "deleted_at" IS NULL DO UPDATE SET "name" = EXCLUDED."name"`},
		{"postgres do nothing", nothing, Postgres, ` ON CONFLICT ("email") WHERE "deleted_at" IS NULL DO NOTHING`},
		{"mysql", ins, MySQL, " ON DUPLICATE KEY UPDATE `name` = VALUES(`name`)"},
		{"mssql", ins, MSSQL, ` ON tgt.[email] = src.[email] AND tgt.[deleted_at] IS NULL AND src.[deleted_at] IS NULL WHEN MATCHED THEN UPDATE SET tgt.[name] = src.[name]`},
		{"mssql do nothing", nothing, MSSQL, ` ON tgt.[email] = src.[email] AND tgt.[deleted_at] IS NULL AND src.[deleted_at] IS NULL WHEN NOT MATCHED`},
	}
	for _, c := range cases {
		q, _, err := c.ins.Build(c.d)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !strings.Contains(q, c.want) {
			t.Errorf("%s:\n got %s\nwant %s", c.name, q, c.want)
		}
	}
}
