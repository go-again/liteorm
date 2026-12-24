package orm

import (
	"context"
	"errors"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

type optParent struct{ ID int64 }

func (optParent) TableName() string { return "opt_parents" }

type optChild struct {
	ID       int64
	ParentID int64
	Parent   *optParent `orm:"fk:parent_id"`
}

func (optChild) TableName() string { return "opt_children" }

type optBlobA struct {
	ID   int64
	Body LOB
}

func (optBlobA) TableName() string { return "opt_blob_a" }

type optBlobB struct {
	ID   int64
	Body LOB
}

func (optBlobB) TableName() string { return "opt_blob_b" }

// AutoMigrateAll applies its options to every model.
func TestAutoMigrateAllAppliesOptions(t *testing.T) {
	ctx := context.Background()
	sess := &catalogSession{d: sqlgen.SQLite}
	if err := AutoMigrateAll(ctx, sess, []any{optParent{}, &optChild{}}, WithForeignKeys()); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(sess.execs, "\n"); !strings.Contains(got, `FOREIGN KEY ("parent_id") REFERENCES "opt_parents"`) {
		t.Errorf("WithForeignKeys had no effect:\n%s", got)
	}

	prev := lobProvisioner
	defer func() { lobProvisioner = prev }()
	chunks := map[string]int{}
	lobProvisioner = func(_ context.Context, _ liteorm.Session, store string, o LOBProvisionOptions) error {
		chunks[store] = o.ChunkSize
		return nil
	}
	if err := AutoMigrateAll(ctx, &catalogSession{d: sqlgen.SQLite}, []any{optBlobA{}, optBlobB{}}, WithLOBChunkSize("Body", 4096)); err != nil {
		t.Fatal(err)
	}
	if chunks["opt_blob_a_body"] != 4096 || chunks["opt_blob_b_body"] != 4096 {
		t.Errorf("chunk sizes = %v, want 4096 for both stores", chunks)
	}
}

// An option that names one model's parts, or an invalid one, is an error before
// any statement runs.
func TestAutoMigrateAllRejectsPerModelOptions(t *testing.T) {
	for _, tc := range []struct {
		name string
		opt  MigrateOption
		want string
	}{
		{"previous table names", WithPreviousTableNames("old_blobs"), "WithPreviousTableNames"},
		{"LOB field one model lacks", WithLOBChunkSize("Body", 4096), `not an orm.LOB field on "opt_parents"`},
		{"invalid option", WithLOBChunkSize("Body", -1), "between 1 and"},
		{"nil report", WithChangedIndexReport(nil), "nil function"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess := &catalogSession{d: sqlgen.SQLite}
			err := AutoMigrateAll(context.Background(), sess, []any{optBlobA{}, optParent{}}, tc.opt)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("AutoMigrateAll = %v, want an error containing %q", err, tc.want)
			}
			if len(sess.execs) != 0 {
				t.Errorf("statements run before the error: %q", sess.execs)
			}
		})
	}
}

// A comment line stays one line whatever the names in it hold.
func TestCommentLineIsOneLine(t *testing.T) {
	got := commentLine("drop a\nDROP TABLE x;\r\x00\u2028\u0085 */ é")
	if want := `-- drop a\nDROP TABLE x;\r\x00\u2028\u0085 */ é`; got != want {
		t.Errorf("commentLine = %q, want %q", got, want)
	}
}

// A live index whose catalog predicate is not one expression is not rebuilt from
// it: the down script gets a note.
func TestRecreateIndexRefusesUnsafePredicate(t *testing.T) {
	for _, tc := range []struct {
		where string
		d     dialect.Dialect
		safe  bool
	}{
		{`x > 1`, sqlgen.SQLite, true},
		{`"a;b" <> ';--' AND [c;d] = 1`, sqlgen.SQLite, true},
		{`(x = ANY (ARRAY['a'::text]))`, sqlgen.Postgres, true},
		{`x; DROP TABLE v; --" ON t(a) WHERE b`, sqlgen.SQLite, false},
		{`x > 1 -- note`, sqlgen.SQLite, false},
		{`x > 1 /* note`, sqlgen.SQLite, false},
		{`x) ; (y`, sqlgen.SQLite, false},
		{`(x > 1`, sqlgen.SQLite, false},
		{`x = 'it''`, sqlgen.SQLite, false},
		{`"x`, sqlgen.SQLite, false},
	} {
		got := recreateIndexSQL(tc.d, indexSpec{Name: "ix", Table: "t", Columns: []string{"a"}, Where: tc.where})
		if safe := !strings.HasPrefix(got, sqlComment); safe != tc.safe {
			t.Errorf("predicate %q: %s", tc.where, got)
		}
	}
}

func TestReplaceIndexSQL(t *testing.T) {
	live := indexSpec{Name: "idx_a", Table: "t", Columns: []string{"a"}, Unique: true}
	model := indexSpec{Name: "ux_a", Table: "t", Columns: []string{"a"}, Unique: true, Where: "del IS NULL"}
	for _, tc := range []struct {
		d    dialect.Dialect
		want string
	}{
		{sqlgen.SQLite, `DROP INDEX "idx_a" | CREATE UNIQUE INDEX "ux_a" ON "t" ("a") WHERE del IS NULL`},
		{sqlgen.Postgres, `DROP INDEX "idx_a" | CREATE UNIQUE INDEX "ux_a" ON "t" ("a") WHERE del IS NULL`},
		{sqlgen.MSSQL, `DROP INDEX [idx_a] ON [t] | CREATE UNIQUE INDEX [ux_a] ON [t] ([a]) WHERE del IS NULL`},
		{sqlgen.MySQL, "ALTER TABLE `t` DROP INDEX `idx_a`, ADD UNIQUE INDEX `ux_a` ((CASE WHEN `del` IS NULL THEN `a` ELSE NULL END))"},
	} {
		stmts, ok, err := replaceIndexSQL(tc.d, live, model)
		if err != nil || !ok || strings.Join(stmts, " | ") != tc.want {
			t.Errorf("%s: %q, %v, %v\nwant %s", tc.d.Name(), stmts, ok, err, tc.want)
		}
	}
	live.Constraint = true
	if stmts, ok, err := replaceIndexSQL(sqlgen.SQLite, live, model); ok || err != nil || stmts != nil {
		t.Errorf("a UNIQUE constraint on SQLite: %q, %v, %v, want not replaceable", stmts, ok, err)
	}
	if stmts, _, _ := replaceIndexSQL(sqlgen.Postgres, live, model); len(stmts) != 2 || stmts[0] != `ALTER TABLE "t" DROP CONSTRAINT "idx_a"` {
		t.Errorf("a UNIQUE constraint on Postgres: %q", stmts)
	}
}

type optNulls struct {
	ID    int64
	Email *string `orm:"email,unique"`
	Code  string  `orm:"code,notnull,unique"`
	A     *string `orm:"a,uniqueindex:ux_ab"`
	B     string  `orm:"b,notnull,uniqueindex:ux_ab"`
	C     *string `gorm:"uniqueIndex:ux_c,where:c IS NOT NULL AND id > 0"`
	D     *string `gorm:"uniqueIndex:ux_d,where:id > 0 OR id < -5"`
	E     *string `orm:"e,index"`
}

func (optNulls) TableName() string { return "opt_nulls" }

// Where a unique index counts NULLs as equal, the index of a nullable column
// covers the rows where it is not null; every other index is as declared.
func TestUniqueIndexExemptsNulls(t *testing.T) {
	s, err := SchemaOf[optNulls]()
	if err != nil {
		t.Fatal(err)
	}
	wheres := func(d dialect.Dialect) map[string]string {
		out := map[string]string{}
		specs, err := modelIndexSpecs(s, d)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range specs {
			out[spec.Name] = spec.Where
		}
		return out
	}
	want := map[string]string{
		"ux_opt_nulls_email": "[email] IS NOT NULL",
		"ux_opt_nulls_code":  "",
		"ux_ab":              "[a] IS NOT NULL",
		"ux_c":               "c IS NOT NULL AND id > 0",
		"ux_d":               "(id > 0 OR id < -5) AND [d] IS NOT NULL",
		"ix_opt_nulls_e":     "",
	}
	got := wheres(sqlgen.MSSQL)
	for name, w := range want {
		if g, ok := got[name]; !ok || g != w {
			t.Errorf("SQL Server %s: WHERE %q (declared %v), want %q", name, g, ok, w)
		}
	}
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL} {
		if w := wheres(d)["ux_opt_nulls_email"]; w != "" {
			t.Errorf("%s: WHERE %q, want none", d.Name(), w)
		}
	}
}

func TestDefaultLiteral(t *testing.T) {
	f := &Field{Default: `a\b's`, dialField: dialect.Field{GoType: "string"}}
	for _, tc := range []struct {
		d    dialect.Dialect
		def  string
		want string
	}{
		{sqlgen.SQLite, `a\b's`, `'a\b''s'`},
		{sqlgen.Postgres, `a\b's`, `E'a\\b''s'`},
		{sqlgen.Postgres, `it's`, `'it''s'`},
		{sqlgen.MSSQL, `a\b's`, `'a\b''s'`},
		{sqlgen.MSSQL, `größe`, `N'größe'`},
		{sqlgen.MySQL, `a\b's`, `_utf8mb4 0x615c622773`},
		{sqlgen.MySQL, `it's`, `'it''s'`},
		{sqlgen.MySQL, ``, `''`},
		{sqlgen.MySQL, `'raw\n'`, `'raw\n'`},
		{sqlgen.Postgres, `null`, `null`},
		{sqlgen.Postgres, `'null'`, `'null'`},
		{sqlgen.MySQL, `(UPPER('a\b'))`, `(UPPER('a\b'))`},
	} {
		f.Default = tc.def
		if got := defaultLiteral(f, tc.d); got != tc.want {
			t.Errorf("%s: default %q renders as %s, want %s", tc.d.Name(), tc.def, got, tc.want)
		}
	}
}

// racingSession fails its first CREATE TABLE as if another process had just
// created the table, which the catalog shows from then on.
type racingSession struct{ catalogSession }

func (s *racingSession) ExecContext(ctx context.Context, query string, args ...any) (liteorm.Result, error) {
	if len(s.tables) == 0 && strings.HasPrefix(query, "CREATE TABLE") {
		s.tables = map[string][]string{"opt_parents": {"id"}}
		return nil, errRaced
	}
	return s.catalogSession.ExecContext(ctx, query, args...)
}

var errRaced = errors.New("table already exists")

// A session that can't take a lock still tolerates a table another one created
// meanwhile, and returns an error that is not a lost race.
func TestAutoMigrateToleratesATableCreatedMeanwhile(t *testing.T) {
	sess := &racingSession{catalogSession{d: sqlgen.MySQL}}
	if err := AutoMigrate[optParent](context.Background(), sess); err != nil {
		t.Errorf("AutoMigrate = %v, want the race tolerated", err)
	}
	sess = &racingSession{catalogSession{d: sqlgen.MySQL}}
	if err := AutoMigrate[optBlobA](context.Background(), sess); !errors.Is(err, errRaced) {
		t.Errorf("AutoMigrate = %v, want the error of a table that is still missing", err)
	}
}
