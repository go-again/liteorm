package orm

import (
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// ixdOrm and ixdGorm declare the same indexes, one in each tag.
type ixdOrm struct {
	ID    int64
	Grp   int64  `orm:"grp,index:ix_pair:1"`
	Due   *int64 `orm:"due,index:ix_pair:2:desc,index:ix_due:DESC"`
	Seen  int64  `orm:"seen,index::desc,index:ix_seen:1:asc"`
	Token string `orm:"token,uniqueindex::desc"`
}

func (ixdOrm) TableName() string { return "ixd" }

type ixdGorm struct {
	ID    int64
	Grp   int64  `gorm:"index:ix_pair,priority:1"`
	Due   *int64 `gorm:"index:ix_pair,priority:2,sort:desc;index:ix_due,sort:DESC"`
	Seen  int64  `gorm:"index:,sort:desc;index:ix_seen,sort:asc"`
	Token string `gorm:"uniqueIndex:,sort:desc"`
}

func (ixdGorm) TableName() string { return "ixd" }

// A direction in either tag is that of its column in the index it is attached to,
// and is rendered on every dialect, with the NULL order a typed ORDER BY term asks
// for where the dialect places NULLs.
func TestIndexDirection(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeFor[ixdOrm](), reflect.TypeFor[ixdGorm]()} {
		s, err := SchemaOfType(typ)
		if err != nil {
			t.Fatal(err)
		}
		if ix := findIndex(s.Indexes, "ix_pair"); !slices.Equal(ix.Desc, []bool{false, true}) {
			t.Errorf("%s: ix_pair Desc = %v, want the second column descending", typ, ix.Desc)
		}
		if ix := findIndex(s.Indexes, "ix_seen"); ix.Desc != nil {
			t.Errorf("%s: ix_seen Desc = %v, want nil for an ascending index", typ, ix.Desc)
		}
		for _, c := range []struct {
			d    dialect.Dialect
			want []string
		}{
			{sqlgen.SQLite, []string{
				`CREATE UNIQUE INDEX "ux_ixd_token" ON "ixd" ("token" DESC)`,
				`CREATE INDEX "ix_pair" ON "ixd" ("grp", "due" DESC)`,
				`CREATE INDEX "ix_due" ON "ixd" ("due" DESC)`,
				`CREATE INDEX "ix_ixd_seen" ON "ixd" ("seen" DESC)`,
				`CREATE INDEX "ix_seen" ON "ixd" ("seen")`,
			}},
			{sqlgen.Postgres, []string{
				`CREATE UNIQUE INDEX "ux_ixd_token" ON "ixd" ("token" DESC)`,
				`CREATE INDEX "ix_pair" ON "ixd" ("grp", "due" DESC NULLS LAST)`,
				`CREATE INDEX "ix_due" ON "ixd" ("due" DESC NULLS LAST)`,
				`CREATE INDEX "ix_ixd_seen" ON "ixd" ("seen" DESC)`,
				`CREATE INDEX "ix_seen" ON "ixd" ("seen")`,
			}},
		} {
			if got, err := indexSQL(s, c.d); err != nil || !slices.Equal(got, c.want) {
				t.Errorf("%s on %s: %v\n got %s\nwant %s", typ, c.d.Name(), err, strings.Join(got, "\n     "), strings.Join(c.want, "\n     "))
			}
		}
	}
}

type ixdSoft struct {
	ID        int64
	Code      string       `orm:"code,uniqueindex:ux_code:desc"`
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (ixdSoft) TableName() string { return "ixd_soft" }

// A unique index over live rows keeps its direction as a functional index too.
func TestIndexDirectionOfLiveRows(t *testing.T) {
	s, err := SchemaOf[ixdSoft]()
	if err != nil {
		t.Fatal(err)
	}
	got, err := indexSQL(s, sqlgen.MySQL)
	if want := "CREATE UNIQUE INDEX `ux_code` ON `ixd_soft` ((CASE WHEN `deleted_at` IS NULL THEN `code` ELSE NULL END) DESC)"; err != nil || got[0] != want {
		t.Errorf("got  %v, %v\nwant %s", got, err, want)
	}
}

// A server that would build a descending column ascending gets an error, before any
// statement; a model without one is not affected.
func TestIndexDirectionUnsupported(t *testing.T) {
	d := sqlgen.MySQLFor(sqlgen.MySQLServer{NoFunctionalIndexes: true, NoDescendingIndexes: true})
	s, err := SchemaOf[ixdOrm]()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := modelIndexSpecs(s, d); !errors.Is(err, liteorm.ErrUnsupported) || !strings.Contains(err.Error(), `descending column "token"`) {
		t.Errorf("err = %v, want ErrUnsupported naming the column", err)
	}
	sess := &catalogSession{d: d}
	if err := AutoMigrate[ixdOrm](t.Context(), sess); !errors.Is(err, liteorm.ErrUnsupported) || len(sess.execs) > 0 {
		t.Errorf("AutoMigrate = %v after %q, want ErrUnsupported before any statement", err, sess.execs)
	}
	if _, err := Diff[ixdOrm](t.Context(), sess); !errors.Is(err, liteorm.ErrUnsupported) {
		t.Errorf("Diff = %v, want ErrUnsupported", err)
	}
	if s, err = SchemaOf[ixShared](); err != nil {
		t.Fatal(err)
	}
	if _, err := modelIndexSpecs(s, d); err != nil {
		t.Errorf("a model without a descending column: %v", err)
	}
}

// The parts of an orm index value come in one order, and each malformed value is an
// error that says what is wrong.
func TestOrmIndexValue(t *testing.T) {
	for v, want := range map[string]indexDecl{
		"index:ix":             {name: "ix", priority: defaultIndexPriority},
		"index:ix:3":           {name: "ix", priority: 3},
		"index:ix:desc":        {name: "ix", priority: defaultIndexPriority, desc: true},
		"index: ix : 3 : Desc": {name: "ix", priority: 3, desc: true},
		"index:ix:asc":         {name: "ix", priority: defaultIndexPriority},
		"index::desc":          {priority: defaultIndexPriority, desc: true},
		"uniqueindex::desc":    {unique: true, priority: defaultIndexPriority, desc: true},
		"index:desc:3":         {name: "desc", priority: 3},
	} {
		if got, err := ormIndexDecls("F", "c,"+v); err != nil || len(got) != 1 || got[0] != want {
			t.Errorf("%s: %+v, %v; want %+v", v, got, err, want)
		}
	}
	for v, want := range map[string]string{
		"index:desc":         "write index::desc",
		"uniqueindex:ASC":    "write uniqueindex::ASC",
		"index::2:desc":      "an index priority needs an index name",
		"index:ix:desc:2":    `index priority "desc" is not an integer`,
		"index:ix:2:down":    `index direction "down" is not asc or desc`,
		"index:ix:2:desc:x":  `index direction "desc:x" is not asc or desc`,
		"index:ix:2:":        `index direction "" is not asc or desc`,
		"index:ix:downwards": `index priority "downwards" is not an integer`,
	} {
		if _, err := ormIndexDecls("F", "c,"+v); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", v, err, want)
		}
	}
}

type ixdTwice struct {
	ID int64
	A  string `gorm:"index:ix_a;index:ix_a,sort:desc"`
}

// One column has one direction in an index.
func TestIndexDirectionConflict(t *testing.T) {
	if _, err := SchemaOf[ixdTwice](); err == nil || !strings.Contains(err.Error(), "different directions") {
		t.Errorf("err = %v, want one about the two directions", err)
	}
}

// A live unique index with a rule of its own is never taken for the model's unique
// index, and is kept whatever the caller asks for; a plain model index has no rule to
// lose.
func TestIndexRules(t *testing.T) {
	rule := indexProperties{rules: []string{"NULLS NOT DISTINCT"}}
	live := []IndexInfo{{Name: "ux", Columns: []string{"a"}, Unique: true, properties: rule}}
	model := Index{Name: "ux", Columns: []string{"a"}, Unique: true}
	plan := claimIndexes("t", []Index{model}, []indexSpec{{Name: "ux", Table: "t", Columns: model.Columns, Unique: true}}, live, foldAll)
	if len(plan.changed) != 1 || len(plan.create) != 0 {
		t.Fatalf("plan = %+v, want the index changed", plan)
	}
	ch := plan.changed[0].change("t", sqlgen.Postgres)
	if ch.Difference != "uniqueness: live with NULLS NOT DISTINCT, model without" || !strings.Contains(ch.Kept, "NULLS NOT DISTINCT") {
		t.Errorf("change = %+v, want the rule in Difference and Kept", ch)
	}
	up, down := renderMigration(mustSteps(t, sqlgen.Postgres, plan))
	for line := range strings.SplitSeq(up+"\n"+down, "\n") {
		if !strings.HasPrefix(line, "-- ") {
			t.Errorf("the migration changes the index: %s", line)
		}
	}
	for _, c := range []struct {
		name        string
		d           dialect.Dialect
		live, model indexSpec
		kept        bool
	}{
		{"plain unique", sqlgen.Postgres, indexSpec{Unique: true}, indexSpec{Unique: true}, false},
		{"model not unique", sqlgen.Postgres, indexSpec{Unique: true, indexProperties: rule}, indexSpec{}, false},
		{"constraint", sqlgen.Postgres, indexSpec{Unique: true, Constraint: true}, indexSpec{Unique: true}, false},
		{"constraint that stays", sqlgen.SQLite, indexSpec{Unique: true, Constraint: true}, indexSpec{Unique: true}, true},
	} {
		if why := keptBecause(c.d, c.live, c.model); (why != "") != c.kept {
			t.Errorf("%s: kept because %q, want kept = %v", c.name, why, c.kept)
		}
	}
}

func mustSteps(t *testing.T, d dialect.Dialect, plan indexPlan) []migrationStep {
	t.Helper()
	steps, err := indexSteps(d, "t", plan, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return steps
}

// ixlLong has unnamed indexes whose GORM names have 64 characters and differ in the
// last one only, and a tag's name of that length.
type ixlLong struct {
	ID                     int64
	ColumnWithARatherLongA string `gorm:"index"`
	ColumnWithARatherLongB string `gorm:"index"`
	ColumnWithARatherLongC string `gorm:"index"`
	Named                  string `gorm:"index:idx_a_name_given_in_a_tag_which_is_exactly_as_long_as_the_others"`
}

func (ixlLong) TableName() string { return "a_table_with_quite_a_long_name_x" }

// An unnamed index has GORM's name for the length of an identifier the database keeps. A
// tag's name is never changed.
func TestGormIndexNameLength(t *testing.T) {
	UseNamingStrategy(GormNaming)
	t.Cleanup(func() { UseNamingStrategy(NativeNaming) })
	s, err := SchemaOf[ixlLong]()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MSSQL} {
		specs, err := modelIndexSpecs(s, d)
		if err != nil {
			t.Fatal(err)
		}
		limit := 64
		if l, ok := d.(dialect.IdentifierLimiter); ok {
			limit = l.MaxIdentifierBytes()
		}
		seen := map[string]bool{}
		for i, spec := range specs {
			gorm := s.Indexes[i].Name
			if len(gorm) != 64 {
				t.Fatalf("%s has %d bytes, want 64", gorm, len(gorm))
			}
			want := gorm
			if s.Indexes[i].full != "" {
				want = scan.FitGormName(s.Indexes[i].full, limit)
			}
			if spec.Name != want {
				t.Errorf("%s: %s is built as %s, want %s", d.Name(), gorm, spec.Name, want)
			}
			seen[spec.Name[:min(limit, len(spec.Name))]] = true
		}
		if len(seen) != len(specs) {
			t.Errorf("%s: %d indexes have %d names", d.Name(), len(specs), len(seen))
		}
	}
}

// TestGeneratedNameOn: two long names that differ stay different on every database, in
// letters of more than one byte too, of which GORM leaves Postgres more than it keeps.
func TestGeneratedNameOn(t *testing.T) {
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MSSQL} {
		for _, long := range []string{strings.Repeat("n", 70), strings.Repeat("ä", 50), strings.Repeat("ä", 70)} {
			a, b := generatedNameOn(long+"1", d), generatedNameOn(long+"2", d)
			if l, ok := d.(dialect.IdentifierLimiter); ok {
				if n := l.MaxIdentifierBytes(); len(a) > n || len(b) > n {
					t.Errorf("%s: %q has %d bytes, of which it keeps %d", d.Name(), a, len(a), n)
				}
			}
			if a == b || utf8.RuneCountInString(a) > 64 || !utf8.ValidString(a) {
				t.Errorf("%s: %q and %q, want two names of 64 characters or less", d.Name(), a, b)
			}
		}
	}
}
