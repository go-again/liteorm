package sqlite_test

import (
	"context"
	"strings"
	"testing"

	"liteorm.org/orm"
)

// genMix differs from its live table in every way GenerateMigration reports:
// added columns (one under the other naming strategy), removed columns, a type
// change, a superseded index, a new index and indexes the model drops.
type genMix struct {
	ID      int64
	Name    string `orm:"name,index:ix_gen_mix_name"`
	Code    string `orm:"code"`
	Email   string `orm:"email,uniqueindex"`
	Price   int64  `orm:"price"`
	TLSMode string
}

func (genMix) TableName() string { return "gen_mix" }

// GenerateMigration emits column changes before index changes, and the columns to drop
// after them, each group in a fixed order, and its down script undoes the up script in reverse order.
func TestGenerateMigrationFullScript(t *testing.T) {
	ctx := context.Background()
	db := openIndexDB(t)
	execAll(t, db,
		`CREATE TABLE gen_mix (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT, code INTEGER, tls_mode TEXT, legacy TEXT, zombie TEXT, UNIQUE (zombie))`,
		`CREATE INDEX ix_gen_mix_name ON gen_mix (name, code)`,
		`CREATE UNIQUE INDEX ux_gen_mix_legacy ON gen_mix (legacy)`)
	up, down, err := orm.GenerateMigration[genMix](ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	wantUp := `ALTER TABLE "gen_mix" ADD COLUMN "email" TEXT;
ALTER TABLE "gen_mix" ADD COLUMN "price" INTEGER;
-- naming collision (not added): orm: table gen_mix: field TLSMode resolves to column "tlsmode", but the table has "tls_mode", the same field under the other naming strategy; refusing to add a duplicate column (name the column explicitly, e.g. orm:"tls_mode", or use the naming strategy the table was created with)
-- reviewable type change (INTEGER -> TEXT): the column type cannot be changed in place — rebuild gen_mix to change code to TEXT;
DROP INDEX "ix_gen_mix_name";
CREATE INDEX "ix_gen_mix_name" ON "gen_mix" ("name");
CREATE UNIQUE INDEX "ux_gen_mix_email" ON "gen_mix" ("email");
-- the UNIQUE table constraint behind sqlite_autoindex_gen_mix_1 cannot be dropped in place — rebuild gen_mix without it
-- destructive (review before applying): DROP INDEX "ux_gen_mix_legacy";
-- destructive (review before applying): ALTER TABLE "gen_mix" DROP COLUMN "tls_mode";
-- destructive (review before applying): ALTER TABLE "gen_mix" DROP COLUMN "legacy";
-- destructive (review before applying): ALTER TABLE "gen_mix" DROP COLUMN "zombie";`
	wantDown := `-- restore column zombie (TEXT) manually
-- restore column legacy (TEXT) manually
-- restore column tls_mode (TEXT) manually
-- if dropped, restore with: CREATE UNIQUE INDEX "ux_gen_mix_legacy" ON "gen_mix" ("legacy");
-- if dropped: restore the UNIQUE table constraint behind sqlite_autoindex_gen_mix_1 by rebuilding gen_mix
DROP INDEX "ux_gen_mix_email";
DROP INDEX "ix_gen_mix_name";
CREATE INDEX "ix_gen_mix_name" ON "gen_mix" ("name", "code");
-- revert code to INTEGER manually
ALTER TABLE "gen_mix" DROP COLUMN "price";
ALTER TABLE "gen_mix" DROP COLUMN "email";`
	if up != wantUp {
		t.Errorf("up =\n%s\nwant\n%s", up, wantUp)
	}
	if down != wantDown {
		t.Errorf("down =\n%s\nwant\n%s", down, wantDown)
	}
}

type hostileItem struct{ ID int64 }

func (hostileItem) TableName() string { return "hostile_items" }

// TestGenerateMigrationHostileNames: names, types and predicates come from the
// live database and may hold a line break or a comment terminator. None of them
// ends the comment it is written in: neither script runs anything because of it.
func TestGenerateMigrationHostileNames(t *testing.T) {
	ctx := context.Background()
	db := openIndexDB(t)
	const evil = "x\nDROP TABLE victims; -- */ DROP TABLE victims;\r\nDROP TABLE victims;"
	q := func(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
	for _, stmt := range []string{
		"CREATE TABLE victims (id INTEGER PRIMARY KEY)",
		"CREATE TABLE hostile_items (id INTEGER PRIMARY KEY, " + q(evil) + " TEXT, y " + q(evil) + ")",
		"CREATE INDEX " + q("ix"+evil) + " ON hostile_items (" + q(evil) + ")",
		"CREATE INDEX ix_expr" + " ON hostile_items (lower(" + q(evil) + "))",
		"CREATE INDEX ix_where ON hostile_items (y) WHERE " + q(evil) + " IS NOT NULL",
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	up, down, err := orm.GenerateMigration[hostileItem](ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	for name, script := range map[string]string{"up": up, "down": down} {
		if len(script) == 0 {
			t.Errorf("%s is empty", name)
		}
		for _, line := range strings.FieldsFunc(script, func(r rune) bool { return r == '\n' || r == '\r' }) {
			if !strings.HasPrefix(line, "-- ") {
				t.Errorf("%s has a line outside a comment: %q", name, line)
			}
		}
		if _, err := db.ExecContext(ctx, script); err != nil {
			t.Errorf("run %s: %v", name, err)
		}
		if _, err := db.ExecContext(ctx, "SELECT id FROM victims"); err != nil {
			t.Fatalf("after %s: %v", name, err)
		}
	}
}
