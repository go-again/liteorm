package sqlite_test

import (
	"context"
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

// GenerateMigration emits column changes before index changes, each group in a
// fixed order, and its down script undoes the up script in reverse order.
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
-- destructive (review before applying): ALTER TABLE "gen_mix" DROP COLUMN "tls_mode";
-- destructive (review before applying): ALTER TABLE "gen_mix" DROP COLUMN "legacy";
-- destructive (review before applying): ALTER TABLE "gen_mix" DROP COLUMN "zombie";
-- reviewable type change (INTEGER -> TEXT): the column type cannot be changed in place — rebuild gen_mix to change code to TEXT;
DROP INDEX "ix_gen_mix_name";
CREATE INDEX "ix_gen_mix_name" ON "gen_mix" ("name");
CREATE UNIQUE INDEX "ux_gen_mix_email" ON "gen_mix" ("email");
-- the UNIQUE table constraint behind sqlite_autoindex_gen_mix_1 cannot be dropped in place — rebuild gen_mix without it
-- destructive (review before applying): DROP INDEX "ux_gen_mix_legacy";`
	wantDown := `-- if dropped, restore with: CREATE UNIQUE INDEX "ux_gen_mix_legacy" ON "gen_mix" ("legacy");
-- if dropped: restore the UNIQUE table constraint behind sqlite_autoindex_gen_mix_1 by rebuilding gen_mix
DROP INDEX "ux_gen_mix_email";
DROP INDEX "ix_gen_mix_name";
CREATE INDEX "ix_gen_mix_name" ON "gen_mix" ("name", "code");
-- revert code to INTEGER manually
-- restore column zombie (TEXT) manually
-- restore column legacy (TEXT) manually
-- restore column tls_mode (TEXT) manually
ALTER TABLE "gen_mix" DROP COLUMN "price";
ALTER TABLE "gen_mix" DROP COLUMN "email";`
	if up != wantUp {
		t.Errorf("up =\n%s\nwant\n%s", up, wantUp)
	}
	if down != wantDown {
		t.Errorf("down =\n%s\nwant\n%s", down, wantDown)
	}
}
