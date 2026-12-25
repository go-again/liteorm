package orm

import (
	"context"
	"database/sql"
	"reflect"
	"slices"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

type ixShared struct {
	ID       int64
	FileType string `gorm:"not null;index:idx_cv_file"`
	FileName string `gorm:"not null;index:idx_cv_file"`
	A        string `gorm:"uniqueIndex:idx_a_b"`
	B        string `gorm:"uniqueIndex:idx_a_b"`
}

func (ixShared) TableName() string { return "ix_shared" }

type ixGormPriority struct {
	ID int64
	P1 string `gorm:"index:idx_prio,priority:2"`
	P2 string `gorm:"index:idx_prio,priority:1"`
	P3 string `gorm:"index:idx_prio"` // default priority 10 sorts last
}

func (ixGormPriority) TableName() string { return "ix_gorm_priority" }

type ixOrmPriority struct {
	ID int64
	P1 string `orm:"p1,index:idx_prio:2"`
	P2 string `orm:"p2,index:idx_prio:1"`
	U1 string `orm:"u1,uniqueindex:ux_pair:5"`
	U2 string `orm:"u2,uniqueindex:ux_pair:4"`
}

func (ixOrmPriority) TableName() string { return "ix_orm_priority" }

type ixTwoIndexes struct {
	ID    int64
	Owner string `gorm:"index:idx_a;index:idx_b"`
	Kind  string `gorm:"index:idx_b"`
}

func (ixTwoIndexes) TableName() string { return "ix_two" }

type ixGormSubOptions struct {
	ID     int64
	Code   string `gorm:"index:,unique"`
	Region string `gorm:"index:idx_live,class:UNIQUE,where:region <> ''"`
	Asc    string `gorm:"index:idx_sorted,sort:asc"`
}

func (ixGormSubOptions) TableName() string { return "ix_sub" }

type ixClash struct {
	ID int64
	A  string `gorm:"index:idx_x"`
	B  string `gorm:"uniqueIndex:idx_x"`
}

func (ixClash) TableName() string { return "ix_clash" }

type ixWhereClash struct {
	ID int64
	A  string `gorm:"index:idx_w,where:a <> ''"`
	B  string `gorm:"index:idx_w,where:b <> ''"`
}

func (ixWhereClash) TableName() string { return "ix_where_clash" }

type ixUnsupported struct {
	ID int64
	A  string `gorm:"index:idx_u,collate:nocase"`
}

func (ixUnsupported) TableName() string { return "ix_unsupported" }

type ixUnsupportedSort struct {
	ID int64
	A  string `gorm:"uniqueIndex:idx_s,sort:random"`
}

func (ixUnsupportedSort) TableName() string { return "ix_unsupported_sort" }

type ixDupColumn struct {
	ID int64
	A  string `gorm:"index:idx_d,priority:1;index:idx_d,priority:2"`
}

func (ixDupColumn) TableName() string { return "ix_dup" }

type ixRepeated struct {
	ID int64
	A  string `gorm:"unique;uniqueIndex"`
	B  string `gorm:"index:idx_b;index:idx_b"`
}

func (ixRepeated) TableName() string { return "ix_repeated" }

type ixSoftDelete struct {
	ID        int64
	Email     string       `orm:"email,unique"`
	Slug      string       `orm:"slug,index"`
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (ixSoftDelete) TableName() string { return "ix_soft" }

type ixPlainIncludeDeleted struct {
	ID int64
	A  string `gorm:"index:idx_p,includeDeleted"`
}

func (ixPlainIncludeDeleted) TableName() string { return "ix_plain_include_deleted" }

// ixIncludeDeleted declares unique indexes over every row, in an orm and in a gorm tag,
// one of them composite with the option on one member.
type ixIncludeDeleted struct {
	ID        int64
	Email     string       `orm:"email,uniqueindex::includedeleted,index"`
	Tenant    int64        `orm:"tenant,uniqueindex:idx_pair:2"`
	Code      string       `orm:"code,uniqueindex:idx_pair:1:desc:length=8:IncludeDeleted"`
	Gorm      string       `gorm:"uniqueIndex:idx_g,includeDeleted"`
	Live      string       `gorm:"uniqueIndex:idx_live"`
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (ixIncludeDeleted) TableName() string { return "ix_incl" }

type ixSoftDeleteIndexed struct {
	ID        int64
	DeletedAt sql.NullTime `gorm:"index;softDelete"`
}

func (ixSoftDeleteIndexed) TableName() string { return "ix_soft_indexed" }

type ixUniqueAndIndex struct {
	ID   int64
	Name string `orm:"name,unique,index"`
}

func (ixUniqueAndIndex) TableName() string { return "ix_unique_and_index" }

func indexesOf(t *testing.T, typ reflect.Type) []Index {
	t.Helper()
	s, err := SchemaOfType(typ)
	if err != nil {
		t.Fatal(err)
	}
	return s.Indexes
}

func findIndex(ixs []Index, name string) *Index {
	for i := range ixs {
		if ixs[i].Name == name {
			return &ixs[i]
		}
	}
	return nil
}

func TestIndexSharedNameFormsComposite(t *testing.T) {
	ixs := indexesOf(t, reflect.TypeFor[ixShared]())
	if len(ixs) != 2 {
		t.Fatalf("indexes = %+v, want idx_a_b and idx_cv_file", ixs)
	}
	ab, cv := findIndex(ixs, "idx_a_b"), findIndex(ixs, "idx_cv_file")
	if ab == nil || !ab.Unique || !reflect.DeepEqual(ab.Columns, []string{"a", "b"}) {
		t.Errorf("idx_a_b = %+v, want unique (a, b)", ab)
	}
	if cv == nil || cv.Unique || !reflect.DeepEqual(cv.Columns, []string{"file_type", "file_name"}) {
		t.Errorf("idx_cv_file = %+v, want non-unique (file_type, file_name)", cv)
	}
	s, _ := SchemaOf[ixShared]()
	stmts, err := indexSQL(s, sqlgen.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`CREATE UNIQUE INDEX "idx_a_b" ON "ix_shared" ("a", "b")`,
		`CREATE INDEX "idx_cv_file" ON "ix_shared" ("file_type", "file_name")`,
	}
	if !reflect.DeepEqual(stmts, want) {
		t.Errorf("indexSQL =\n%q\nwant\n%q", stmts, want)
	}
}

func TestIndexPriorityOrdering(t *testing.T) {
	g := findIndex(indexesOf(t, reflect.TypeFor[ixGormPriority]()), "idx_prio")
	if g == nil || !reflect.DeepEqual(g.Columns, []string{"p2", "p1", "p3"}) {
		t.Errorf("gorm idx_prio = %+v, want (p2, p1, p3)", g)
	}
	ixs := indexesOf(t, reflect.TypeFor[ixOrmPriority]())
	if o := findIndex(ixs, "idx_prio"); o == nil || !reflect.DeepEqual(o.Columns, []string{"p2", "p1"}) {
		t.Errorf("orm idx_prio = %+v, want (p2, p1)", o)
	}
	if u := findIndex(ixs, "ux_pair"); u == nil || !u.Unique || !reflect.DeepEqual(u.Columns, []string{"u2", "u1"}) {
		t.Errorf("orm ux_pair = %+v, want unique (u2, u1)", u)
	}
}

func TestIndexRepeatedEntriesOnOneField(t *testing.T) {
	ixs := indexesOf(t, reflect.TypeFor[ixTwoIndexes]())
	a, b := findIndex(ixs, "idx_a"), findIndex(ixs, "idx_b")
	if a == nil || !reflect.DeepEqual(a.Columns, []string{"owner"}) {
		t.Errorf("idx_a = %+v, want (owner)", a)
	}
	if b == nil || !reflect.DeepEqual(b.Columns, []string{"owner", "kind"}) {
		t.Errorf("idx_b = %+v, want (owner, kind)", b)
	}
}

func TestIndexGormSubOptions(t *testing.T) {
	ixs := indexesOf(t, reflect.TypeFor[ixGormSubOptions]())
	if c := findIndex(ixs, "ux_ix_sub_code"); c == nil || !c.Unique {
		t.Errorf("index:,unique = %+v, want unique ux_ix_sub_code (indexes %+v)", c, ixs)
	}
	r := findIndex(ixs, "idx_live")
	if r == nil || !r.Unique || r.Where != "region <> ''" {
		t.Errorf("idx_live = %+v, want unique with where", r)
	}
	if findIndex(ixs, "idx_sorted") == nil {
		t.Errorf("idx_sorted missing: %+v", ixs)
	}
	for _, ix := range ixs {
		if strings.ContainsAny(ix.Name, ",:") {
			t.Errorf("option leaked into index name %q", ix.Name)
		}
	}
	s, _ := SchemaOf[ixGormSubOptions]()
	stmts, err := indexSQL(s, sqlgen.Postgres)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(stmts, `CREATE UNIQUE INDEX "idx_live" ON "ix_sub" ("region") WHERE region <> ''`) {
		t.Errorf("postgres stmts = %q", stmts)
	}
	if _, err := indexSQL(s, sqlgen.MySQL); err == nil || !strings.Contains(err.Error(), "partial") {
		t.Errorf("MySQL with a where predicate: err = %v, want a no-partial-index error", err)
	}
}

func TestIndexResolutionErrors(t *testing.T) {
	cases := []struct {
		typ  reflect.Type
		want string
	}{
		{reflect.TypeFor[ixClash](), "unique on one field and non-unique"},
		{reflect.TypeFor[ixWhereClash](), "conflicting where"},
		{reflect.TypeFor[ixUnsupported](), `"collate:nocase" is not supported`},
		{reflect.TypeFor[ixUnsupportedSort](), "sort order"},
		{reflect.TypeFor[ixDupColumn](), "listed twice"},
		{reflect.TypeFor[ixPlainIncludeDeleted](), "option of a unique index"},
	}
	for _, c := range cases {
		_, err := SchemaOfType(c.typ)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.typ.Name(), err, c.want)
		}
	}
}

func TestIndexRepeatedIdenticalDeclaration(t *testing.T) {
	ixs := indexesOf(t, reflect.TypeFor[ixRepeated]())
	if len(ixs) != 2 || ixs[0].Name != "ux_ix_repeated_a" || !reflect.DeepEqual(ixs[1].Columns, []string{"b"}) {
		t.Errorf("indexes = %+v, want ux_ix_repeated_a (a) and idx_b (b)", ixs)
	}
}

func TestIndexOrmTagErrors(t *testing.T) {
	for _, tag := range []string{"a,index::2", "a,index:idx:x", "a,unique:idx_u"} {
		if _, err := ormIndexDecls("A", tag); err == nil {
			t.Errorf("ormIndexDecls(%q) = nil error", tag)
		}
	}
	// A standalone index sub-option can't say which index it belongs to.
	for _, tag := range []string{"a,index:idx,priority:2", "a,index:idx,where:a <> ''", "a,uniqueindex:ux,sort:asc", "a,index,length:10"} {
		_, err := ormIndexDecls("A", tag)
		if err == nil || !strings.Contains(err.Error(), "index:<name>:<priority>") {
			t.Errorf("ormIndexDecls(%q) = %v, want an error pointing at index:<name>:<priority>", tag, err)
		}
	}
	// unique is a flag: a repeated one takes its last value; index entries each
	// declare an index of their own.
	for tag, want := range map[string]int{"a,unique:false": 0, "a,unique,unique:false": 0, "a,unique:false,unique": 1, "a,unique,unique": 1, "a,unique,index,unique:false": 1} {
		if d, err := ormIndexDecls("A", tag); err != nil || len(d) != want {
			t.Errorf("ormIndexDecls(%q) = %+v, %v; want %d declarations", tag, d, err, want)
		}
	}
	for tag, want := range map[string]int{"unique;unique:false": 0, "unique:false;unique": 1, "unique;index:ix_a;unique:false": 1} {
		if d, err := gormIndexDecls("A", tag); err != nil || len(d) != want {
			t.Errorf("gormIndexDecls(%q) = %+v, %v; want %d declarations", tag, d, err, want)
		}
	}
}

func TestIndexSoftDelete(t *testing.T) {
	ixs := indexesOf(t, reflect.TypeFor[ixSoftDelete]())
	names := make([]string, len(ixs))
	for i, ix := range ixs {
		names[i] = ix.Name
	}
	want := []string{"ux_ix_soft_email", "ix_ix_soft_slug", "ix_ix_soft_deleted_at"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("index names = %v, want %v", names, want)
	}
	if !ixs[0].LiveRowsOnly || !ixs[2].Implied {
		t.Errorf("indexes = %+v", ixs)
	}
	s, _ := SchemaOf[ixSoftDelete]()
	cases := []struct {
		d    dialect.Dialect
		want string
	}{
		{sqlgen.SQLite, `CREATE UNIQUE INDEX "ux_ix_soft_email" ON "ix_soft" ("email") WHERE "deleted_at" IS NULL`},
		{sqlgen.Postgres, `CREATE UNIQUE INDEX "ux_ix_soft_email" ON "ix_soft" ("email") WHERE "deleted_at" IS NULL`},
		{sqlgen.MSSQL, `CREATE UNIQUE INDEX [ux_ix_soft_email] ON [ix_soft] ([email]) WHERE [deleted_at] IS NULL AND [email] IS NOT NULL`},
		{sqlgen.MySQL, "CREATE UNIQUE INDEX `ux_ix_soft_email` ON `ix_soft` ((CASE WHEN `deleted_at` IS NULL THEN `email` ELSE NULL END))"},
	}
	for _, c := range cases {
		stmts, err := indexSQL(s, c.d)
		if err != nil {
			t.Fatal(err)
		}
		if stmts[0] != c.want {
			t.Errorf("%s: %s\nwant %s", c.d.Name(), stmts[0], c.want)
		}
		if !strings.Contains(stmts[2], "deleted_at") || strings.Contains(stmts[2], "UNIQUE") {
			t.Errorf("%s: soft-delete index = %s", c.d.Name(), stmts[2])
		}
	}
	// A declared index on the soft-delete column replaces the implied one.
	ixs = indexesOf(t, reflect.TypeFor[ixSoftDeleteIndexed]())
	if len(ixs) != 1 || ixs[0].Implied || ixs[0].Name != "ix_ix_soft_indexed_deleted_at" {
		t.Errorf("declared soft-delete index = %+v", ixs)
	}
}

// includedeleted makes a unique index of a soft-delete model a full one on every
// dialect, which also serves the lookups of a plain index on the column.
func TestIndexIncludeDeleted(t *testing.T) {
	s, err := SchemaOf[ixIncludeDeleted]()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ux_ix_incl_email", "idx_pair", "idx_g", "idx_live"} {
		if ix := findIndex(s.Indexes, name); ix == nil || !ix.Unique || ix.LiveRowsOnly != (name == "idx_live") {
			t.Errorf("%s = %+v", name, ix)
		}
	}
	if ix := findIndex(s.Indexes, "ix_ix_incl_email"); ix != nil {
		t.Errorf("the plain index beside the full unique one is kept: %+v", ix)
	}
	for _, c := range []struct {
		d    dialect.Dialect
		want string
	}{
		{sqlgen.SQLite, `CREATE UNIQUE INDEX "idx_pair" ON "ix_incl" ("code" DESC, "tenant")`},
		{sqlgen.Postgres, `CREATE UNIQUE INDEX "idx_pair" ON "ix_incl" ("code" DESC, "tenant")`},
		{sqlgen.MSSQL, `CREATE UNIQUE INDEX [idx_pair] ON [ix_incl] ([code] DESC, [tenant]) WHERE [code] IS NOT NULL AND [tenant] IS NOT NULL`},
		{sqlgen.MySQL, "CREATE UNIQUE INDEX `idx_pair` ON `ix_incl` (`code` (8) DESC, `tenant`)"},
	} {
		stmts, err := indexSQL(s, c.d)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(stmts, c.want) {
			t.Errorf("%s: %q\nlacks %s", c.d.Name(), stmts, c.want)
		}
	}
	for tag, want := range map[string]string{
		"a,uniqueindex:includedeleted":        "uniqueindex::includedeleted",
		"a,index:ix:includedeleted":           "option of a unique index",
		"a,uniqueindex:ux,includedeleted":     "is an index sub-option",
		"a,uniqueindex:ux:includedeleted:2":   "priority",
		"a,uniqueindex:ux:includedeleted:asc": "priority",
	} {
		if _, err := ormIndexDecls("A", tag); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ormIndexDecls(%q) = %v, want an error with %q", tag, err, want)
		}
	}
	if _, err := gormIndexDecls("A", "uniqueIndex:ux,includeDeleted:false"); err == nil {
		t.Error("includeDeleted with a value in a gorm tag: no error")
	}
}

// A MySQL server without functional indexes (MariaDB, MySQL before 8.0.13) gets
// a plain unique index for a soft-delete model, and rejects a partial index.
func TestIndexWithoutFunctionalIndexes(t *testing.T) {
	s, _ := SchemaOf[ixSoftDelete]()
	stmts, err := indexSQL(s, sqlgen.MySQLWithoutFunctionalIndexes)
	if err != nil {
		t.Fatal(err)
	}
	if want := "CREATE UNIQUE INDEX `ux_ix_soft_email` ON `ix_soft` (`email`)"; stmts[0] != want {
		t.Errorf("soft-delete unique = %s, want %s", stmts[0], want)
	}
	if specs, err := modelIndexSpecs(s, sqlgen.MySQLWithoutFunctionalIndexes); err != nil || specs[0].Where != "" {
		t.Errorf("model spec carries predicate %q; matching would report a full unique index as drift", specs[0].Where)
	}
	sub, _ := SchemaOf[ixGormSubOptions]()
	if _, err := indexSQL(sub, sqlgen.MySQLWithoutFunctionalIndexes); err == nil {
		t.Error("a where: predicate must be an error without partial or functional indexes")
	}
}

// featureDialect is a dialect advertising a chosen feature set.
type featureDialect struct {
	dialect.Dialect
	feat dialect.Feature
}

func (d featureDialect) Features() dialect.Feature { return d.feat }

// How a soft-delete unique index is scoped follows the dialect's partial- and
// functional-index flags, not its name.
func TestIndexScopeFollowsFeatureFlags(t *testing.T) {
	s, _ := SchemaOf[ixSoftDelete]()
	base := sqlgen.SQLite.Features() &^ (dialect.FeatPartialIndex | dialect.FeatFunctionalIndex)
	cases := []struct {
		feat dialect.Feature
		want string
	}{
		{dialect.FeatPartialIndex, `CREATE UNIQUE INDEX "ux_ix_soft_email" ON "ix_soft" ("email") WHERE "deleted_at" IS NULL`},
		{dialect.FeatFunctionalIndex, `CREATE UNIQUE INDEX "ux_ix_soft_email" ON "ix_soft" ((CASE WHEN "deleted_at" IS NULL THEN "email" ELSE NULL END))`},
		{0, `CREATE UNIQUE INDEX "ux_ix_soft_email" ON "ix_soft" ("email")`},
	}
	for _, c := range cases {
		stmts, err := indexSQL(s, featureDialect{sqlgen.SQLite, base | c.feat})
		if err != nil {
			t.Fatal(err)
		}
		if stmts[0] != c.want {
			t.Errorf("features %b: got %s, want %s", c.feat, stmts[0], c.want)
		}
	}
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MSSQL} {
		if !d.Features().Has(dialect.FeatPartialIndex) {
			t.Errorf("%s should advertise FeatPartialIndex", d.Name())
		}
	}
	for _, d := range []dialect.Dialect{sqlgen.MySQL, sqlgen.MySQLWithoutFunctionalIndexes} {
		if d.Features().Has(dialect.FeatPartialIndex) {
			t.Errorf("%s must not advertise FeatPartialIndex", d.Name())
		}
	}
}

func TestIndexUniqueAndIndexOnOneField(t *testing.T) {
	ixs := indexesOf(t, reflect.TypeFor[ixUniqueAndIndex]())
	if len(ixs) != 1 || ixs[0].Name != "ux_ix_unique_and_index_name" {
		t.Errorf("indexes = %+v, want only the unique index", ixs)
	}
	s, _ := SchemaOf[ixUniqueAndIndex]()
	if f := s.Fields[1]; !f.Unique || f.HasIndex {
		t.Errorf("field %s: Unique = %v, HasIndex = %v; want true, false", f.GoName, f.Unique, f.HasIndex)
	}
}

func TestCanonicalSQL(t *testing.T) {
	cases := map[string]string{
		`"deleted_at" IS NULL`:                         "deleted_at is null",
		`(deleted_at IS NULL)`:                         "deleted_at is null",
		`([deleted_at] IS NULL)`:                       "deleted_at is null",
		"`Deleted_At`  IS\n NULL":                      "deleted_at is null",
		`((status)::text = 'Active'::text)`:            "status = 'Active'",
		`(a = 'It''s') AND (b IS NOT NULL)`:            "a = 'It''s' and b is not null",
		`((x)::character varying(20) <> 'a')`:          "x :: character varying(20) <> 'a'",
		`x != 'a'`:                                     "x <> 'a'",
		`([x]>(0))`:                                    "x > 0",
		`[name] = N'Bob'`:                              "name = 'Bob'",
		`((name)::text ~~ 'a%'::text)`:                 "name like 'a%'",
		`(status = ANY (ARRAY['a'::text, 'b'::text]))`: "status = 'a' or status = 'b'",
		`status IN ('a', 'b')`:                         "status = 'a' or status = 'b'",
		`x BETWEEN 1 AND 5 AND y = 2`:                  "x >= 1 and x <= 5 and y = 2",
		`(a OR b) AND c`:                               "(a or b) and c",
		`lower("Name") = 'x'`:                          "lower(name) = 'x'",
		"(case when (`deleted_at` is null) then `name` else NULL end)": "case when (deleted_at is null) then name else null end",
	}
	for in, want := range cases {
		if got := canonicalSQL(in, foldAll); got != want {
			t.Errorf("canonicalSQL(%q) = %q, want %q", in, got, want)
		}
	}
	same := [][2]string{
		{`("x" > 0) AND "deleted_at" IS NULL`, `((x > 0) AND (deleted_at IS NULL))`},
		{`status <> 'gone'`, `((status)::text <> 'gone'::text)`},
		{`status != 'gone'`, `([status]<>'gone')`},
		{`status = 'active'`, `((status)::text = 'active'::text)`},
	}
	for _, p := range same {
		if !samePredicate(p[0], p[1], foldAll) {
			t.Errorf("samePredicate(%q, %q) = false (%q vs %q)", p[0], p[1], canonicalSQL(p[0], foldAll), canonicalSQL(p[1], foldAll))
		}
	}
	different := [][2]string{
		{`"deleted_at" IS NULL`, ``},
		{`name = 'a b'`, `name = 'ab'`},        // spaces inside a literal are significant
		{`name = 'A'`, `name = 'a'`},           // so is literal case
		{`(a OR b) AND c`, `a OR (b AND c)`},   // precedence-changing parentheses
		{`(a + b) * c > 0`, `a + (b * c) > 0`}, // arithmetic grouping
	}
	for _, p := range different {
		if samePredicate(p[0], p[1], foldAll) {
			t.Errorf("samePredicate(%q, %q) = true, want false (both %q)", p[0], p[1], canonicalSQL(p[0], foldAll))
		}
	}
}

// Catalog renderings that differ from the model's text only in spelling
// compare equal: a cast's type modifier, negative constants, IN lists and
// BETWEEN, as Postgres and SQL Server store them.
func TestCanonicalSQLCatalogForms(t *testing.T) {
	same := [][2]string{
		// Postgres keeps a two-argument type modifier on a cast.
		{`price::numeric(10, 2) > 0`, `((price)::numeric(10,2) > (0)::numeric)`},
		// Negative constants: Postgres quotes and casts them, SQL Server wraps them.
		{`x > -1`, `(x > '-1'::integer)`},
		{`x > -1`, `([x]>(-1))`},
		{`x > -1.5`, `(x > '-1.5'::numeric)`},
		// SQL Server stores IN as an OR chain, NOT IN as an AND chain.
		{`x IN (1, 2)`, `([x]=(1) OR [x]=(2))`},
		{`x NOT IN (1, 2)`, `([x]<>(1) AND [x]<>(2))`},
		{`status IN ('a', 'b') AND y = 2`, `(([status]='a' OR [status]='b') AND [y]=(2))`},
		// Postgres stores a one-element IN as =, and expands BETWEEN.
		{`x IN (1)`, `(x = 1)`},
		{`x BETWEEN 1 AND 5`, `((x >= 1) AND (x <= 5))`},
		{`x NOT BETWEEN 1 AND 5`, `((x < 1) OR (x > 5))`},
		{`c = 1 OR x BETWEEN 1 AND 5`, `((c = 1) OR ((x >= 1) AND (x <= 5)))`},
		{`x IN (1, 2) AND y = 0`, `(([x]=(1) OR [x]=(2)) AND [y]=(0))`},
	}
	for _, p := range same {
		if !samePredicate(p[0], p[1], foldUnquoted) {
			t.Errorf("samePredicate(%q, %q) = false (%q vs %q)", p[0], p[1], canonicalSQL(p[0], foldUnquoted), canonicalSQL(p[1], foldUnquoted))
		}
	}
	different := [][2]string{
		{`x > -1`, `x > 1`},
		{`x > '-1'`, `x > -1`}, // a string literal is not a number unless cast to one
		{`x IN (1, 2) AND y = 0`, `x = 1 OR x = 2 AND y = 0`},
		{`x NOT IN (1, 2)`, `x <> 1 OR x <> 2`},
		{`x NOT BETWEEN 1 AND 5`, `x < 1 AND x > 5`},
		{`x IN (SELECT 1)`, `x = 1`},
	}
	for _, p := range different {
		if samePredicate(p[0], p[1], foldUnquoted) {
			t.Errorf("samePredicate(%q, %q) = true, want false (both %q)", p[0], p[1], canonicalSQL(p[0], foldUnquoted))
		}
	}
}

// Postgres casts with multi-word type names, with or without a type modifier,
// and IN lists on a varchar column, where it casts the array as a whole.
func TestCanonicalSQLPostgresTypeForms(t *testing.T) {
	same := [][2]string{
		{`created_at > '2024-01-01'`, `(created_at > '2024-01-01'::timestamp with time zone)`},
		{`created_at > '2024-01-01'`, `(created_at > '2024-01-01'::timestamp(3) with time zone)`},
		{`starts > '09:00'`, `(starts > '09:00'::time without time zone)`},
		{`d > '1 day'`, `(d > '1 day'::interval day to second)`},
		{`d > '1 day'`, `(d > '1 day'::interval second(3))`},
		{`d > '1 year'`, `(d > '1 year'::interval year to month)`},
		{`code IN ('a', 'b')`, `((code)::text = ANY ((ARRAY['a'::character varying, 'b'::character varying])::text[]))`},
		{`code NOT IN ('a', 'b')`, `((code)::text <> ALL ((ARRAY['a'::character varying, 'b'::character varying])::text[]))`},
		{`code IN ('a', 'b') AND x = 1`, `(((code)::text = ANY ((ARRAY['a'::character varying, 'b'::character varying])::text[])) AND (x = 1))`},
	}
	for _, p := range same {
		if !samePredicate(p[0], p[1], foldUnquoted) {
			t.Errorf("samePredicate(%q, %q) = false (%q vs %q)", p[0], p[1], canonicalSQL(p[0], foldUnquoted), canonicalSQL(p[1], foldUnquoted))
		}
	}
}

func TestLiveRowsKeys(t *testing.T) {
	cols, prefix, scope, ok := liveRowsKeys([]string{
		"(case when (`deleted_at` is null) then `a` else NULL end)",
		"(case when (`deleted_at` is null) then left(`b`,10) else NULL end)",
	}, foldAll)
	if !ok || scope != "deleted_at" || !reflect.DeepEqual(cols, []string{"a", "b"}) || !reflect.DeepEqual(prefix, []int{0, 10}) {
		t.Errorf("liveRowsKeys = %v, %v, %q, %v", cols, prefix, scope, ok)
	}
	if _, _, _, ok := liveRowsKeys([]string{"lower(`name`)"}, foldAll); ok {
		t.Error("an arbitrary expression must not decode")
	}
}

func TestIndexDropAndRecreateSQL(t *testing.T) {
	live := indexSpec{Name: "uni_t_email", Table: "t", Columns: []string{"email"}, Unique: true, Constraint: true}
	if got := dropIndexSQL(sqlgen.Postgres, live); got != `ALTER TABLE "t" DROP CONSTRAINT "uni_t_email";` {
		t.Errorf("postgres drop constraint = %s", got)
	}
	if got := dropIndexSQL(sqlgen.SQLite, live); !strings.HasPrefix(got, "-- ") {
		t.Errorf("sqlite drop constraint should be a note, got %s", got)
	}
	if got := recreateIndexSQL(sqlgen.MSSQL, live); got != `ALTER TABLE [t] ADD CONSTRAINT [uni_t_email] UNIQUE ([email]);` {
		t.Errorf("mssql recreate constraint = %s", got)
	}
	plain := indexSpec{Name: "ix", Table: "t", Columns: []string{"a"}}
	if got := dropIndexSQL(sqlgen.MySQL, plain); got != "DROP INDEX `ix` ON `t`;" {
		t.Errorf("mysql drop = %s", got)
	}
	if got := dropIndexSQL(sqlgen.SQLite, plain); got != `DROP INDEX "ix";` {
		t.Errorf("sqlite drop = %s", got)
	}
	scoped := indexSpec{Name: "ux", Table: "t", Columns: []string{"a"}, Unique: true, Where: "deleted_at IS NULL"}
	if got := recreateIndexSQL(sqlgen.MySQL, scoped); !strings.Contains(got, "CASE WHEN `deleted_at` IS NULL THEN `a` ELSE NULL END") {
		t.Errorf("mysql recreate scoped = %s", got)
	}
}

// A live index is restored with the direction and NULL order of each key column,
// in the position each dialect writes them; the default order is not spelled out.
func TestIndexRecreateKeepsKeyOrder(t *testing.T) {
	desc := []bool{true, false}
	for _, c := range []struct {
		name string
		d    dialect.Dialect
		live indexSpec
		want string
	}{
		{"sqlite", sqlgen.SQLite, indexSpec{Desc: desc}, `CREATE INDEX "ix" ON "t" ("a" DESC, "b");`},
		{"mysql", sqlgen.MySQL, indexSpec{Desc: desc}, "CREATE INDEX `ix` ON `t` (`a` DESC, `b`);"},
		{"mysql live rows", sqlgen.MySQL, indexSpec{Desc: desc, Unique: true, Where: "`gone` IS NULL"},
			"CREATE UNIQUE INDEX `ix` ON `t` ((CASE WHEN `gone` IS NULL THEN `a` ELSE NULL END) DESC, (CASE WHEN `gone` IS NULL THEN `b` ELSE NULL END));"},
		{"mssql partial", sqlgen.MSSQL, indexSpec{Desc: desc, Where: "([b]>(0))"}, `CREATE INDEX [ix] ON [t] ([a] DESC, [b]) WHERE ([b]>(0));`},
		{"mssql constraint", sqlgen.MSSQL, indexSpec{Desc: desc, Unique: true, Constraint: true}, `ALTER TABLE [t] ADD CONSTRAINT [ix] UNIQUE ([a] DESC, [b]);`},
		{"postgres defaults", sqlgen.Postgres, indexSpec{Desc: desc, Nulls: []nullOrder{nullsHigh, nullsHigh}}, `CREATE INDEX "ix" ON "t" ("a" DESC, "b");`},
		{"postgres nulls low", sqlgen.Postgres, indexSpec{Desc: desc, Nulls: []nullOrder{nullsLow, nullsLow}}, `CREATE INDEX "ix" ON "t" ("a" DESC NULLS LAST, "b" NULLS FIRST);`},
		{"no order known", sqlgen.Postgres, indexSpec{}, `CREATE INDEX "ix" ON "t" ("a", "b");`},
	} {
		c.live.Name, c.live.Table, c.live.Columns = "ix", "t", []string{"a", "b"}
		if got := recreateIndexSQL(c.d, c.live); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

// A live index is restored with the properties no model index declares, each where
// its dialect writes it, or with a comment when one of them can't be written.
func TestIndexRecreateKeepsProperties(t *testing.T) {
	desc := []bool{true, false}
	for _, c := range []struct {
		name string
		d    dialect.Dialect
		live indexSpec
		want string
	}{
		{"key column", sqlgen.SQLite, indexSpec{Desc: desc, indexProperties: indexProperties{opts: []string{`COLLATE "NOCASE"`, ""}}},
			`CREATE INDEX "ix" ON "t" ("a" COLLATE "NOCASE" DESC, "b");`},
		{"tail", sqlgen.Postgres, indexSpec{Unique: true, Where: "(b > 0)", indexProperties: indexProperties{tail: "INCLUDE (c) NULLS NOT DISTINCT"}},
			`CREATE UNIQUE INDEX "ix" ON "t" ("a", "b") INCLUDE (c) NULLS NOT DISTINCT WHERE (b > 0);`},
		{"kind", sqlgen.MSSQL, indexSpec{Unique: true, indexProperties: indexProperties{kind: "CLUSTERED"}}, `CREATE UNIQUE CLUSTERED INDEX [ix] ON [t] ([a], [b]);`},
		{"constraint", sqlgen.Postgres, indexSpec{Unique: true, Constraint: true, indexProperties: indexProperties{kind: "NULLS NOT DISTINCT", tail: "DEFERRABLE"}},
			`ALTER TABLE "t" ADD CONSTRAINT "ix" UNIQUE NULLS NOT DISTINCT ("a", "b") DEFERRABLE;`},
		{"lost", sqlgen.Postgres, indexSpec{indexProperties: indexProperties{lost: "hash access method"}},
			`-- restore index ix on t manually: it has a property that can't be restored: hash access method`},
		{"lost constraint", sqlgen.MSSQL, indexSpec{Unique: true, Constraint: true, indexProperties: indexProperties{lost: "fill factor"}},
			`-- restore index ix on t manually: it has a property that can't be restored: fill factor`},
	} {
		c.live.Name, c.live.Table, c.live.Columns = "ix", "t", []string{"a", "b"}
		if got := recreateIndexSQL(c.d, c.live); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

// A generated migration replaces an index in one statement each way on a dialect
// that has one for it, else in a DROP and a CREATE.
func TestReplacementSteps(t *testing.T) {
	live := indexSpec{Name: "old", Table: "t", Columns: []string{"a"}, indexProperties: indexProperties{opts: []string{"(10)"}}}
	c := plannedIndex{live: live, spec: indexSpec{Name: "ix", Table: "t", Columns: []string{"a", "b"}}}
	steps, err := replacementSteps(sqlgen.MySQL, c)
	if want := (migrationStep{
		up:   "ALTER TABLE `t` DROP INDEX `old`, ADD INDEX `ix` (`a`, `b`);",
		down: "ALTER TABLE `t` DROP INDEX `ix`, ADD INDEX `old` (`a` (10));",
	}); err != nil || len(steps) != 1 || steps[0] != want {
		t.Errorf("mysql: %+v, %v; want %+v", steps, err, want)
	}
	c.live.opts = nil
	steps, err = replacementSteps(sqlgen.SQLite, c)
	if want := []migrationStep{
		{up: `DROP INDEX "old";`, down: `CREATE INDEX "old" ON "t" ("a");`},
		{up: `CREATE INDEX "ix" ON "t" ("a", "b");`, down: `DROP INDEX "ix";`},
	}; err != nil || !slices.Equal(steps, want) {
		t.Errorf("sqlite: %+v, %v; want %+v", steps, err, want)
	}
}

type ixSoftUniqueAndIndex struct {
	ID        int64
	Email     string       `orm:"email,unique,index"`
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (ixSoftUniqueAndIndex) TableName() string { return "ix_soft_unique_and_index" }

type ixPartialUniqueAndIndex struct {
	ID   int64
	Code string `gorm:"uniqueIndex:ux_code_live,where:code <> '';index"`
}

func (ixPartialUniqueAndIndex) TableName() string { return "ix_partial_unique_and_index" }

// A unique index that constrains only some rows — every unique index of a
// soft-delete model, or one with a where: predicate — can't serve lookups over
// all rows, so the plain index on the same column is kept beside it.
func TestIndexPartialUniqueKeepsPlainIndex(t *testing.T) {
	t.Run("soft delete", func(t *testing.T) {
		ixs := indexesOf(t, reflect.TypeFor[ixSoftUniqueAndIndex]())
		ux := findIndex(ixs, "ux_ix_soft_unique_and_index_email")
		ix := findIndex(ixs, "ix_ix_soft_unique_and_index_email")
		if ux == nil || !ux.LiveRowsOnly || ix == nil || ix.Unique || ix.Where != "" {
			t.Fatalf("indexes = %+v, want a live-rows unique index and a plain index on email", ixs)
		}
		s, _ := SchemaOf[ixSoftUniqueAndIndex]()
		if f := s.Fields[1]; !f.Unique || !f.HasIndex || f.IndexName != ix.Name {
			t.Errorf("field %s: Unique = %v, HasIndex = %v, IndexName = %q", f.GoName, f.Unique, f.HasIndex, f.IndexName)
		}
		for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MSSQL} {
			stmts, err := indexSQL(s, d)
			if err != nil {
				t.Fatal(err)
			}
			var plain bool
			for _, st := range stmts {
				plain = plain || strings.HasPrefix(st, "CREATE INDEX "+string(d.QuoteIdent(nil, ix.Name))+" ")
			}
			if !plain {
				t.Errorf("%s: no plain email index in %q", d.Name(), stmts)
			}
		}
		sess := &catalogSession{d: sqlgen.SQLite}
		if err := AutoMigrate[ixSoftUniqueAndIndex](context.Background(), sess); err != nil {
			t.Fatal(err)
		}
		want := `CREATE INDEX "ix_ix_soft_unique_and_index_email" ON "ix_soft_unique_and_index" ("email")`
		if !slices.Contains(sess.execs, want) {
			t.Errorf("AutoMigrate ran %q, want %s", sess.execs, want)
		}
	})
	t.Run("where predicate", func(t *testing.T) {
		ixs := indexesOf(t, reflect.TypeFor[ixPartialUniqueAndIndex]())
		if ux, ix := findIndex(ixs, "ux_code_live"), findIndex(ixs, "ix_ix_partial_unique_and_index_code"); ux == nil || ix == nil {
			t.Fatalf("indexes = %+v, want the partial unique index and a plain index on code", ixs)
		}
	})
	t.Run("full unique index still covers", func(t *testing.T) {
		ixs := indexesOf(t, reflect.TypeFor[ixUniqueAndIndex]())
		if len(ixs) != 1 || !ixs[0].Unique {
			t.Errorf("indexes = %+v, want only the unique index", ixs)
		}
	})
}

type ixUniqueDeletedAt struct {
	ID        int64
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete,unique"`
}

func (ixUniqueDeletedAt) TableName() string { return "ix_unique_deleted_at" }

// Under GormNaming, which gives a field's unique and plain index one name, a
// field tagged both still gets the unique index alone when that covers every
// row, and otherwise a plain index with a name of its own.
func TestIndexUniqueAndPlainUnderGormNaming(t *testing.T) {
	UseNamingStrategy(GormNaming)
	t.Cleanup(func() { UseNamingStrategy(NativeNaming) })
	for _, c := range []struct {
		typ  reflect.Type
		want []string
	}{
		{reflect.TypeFor[ixUniqueAndIndex](), []string{"idx_ix_unique_and_index_name unique"}},
		{reflect.TypeFor[ixSoftUniqueAndIndex](), []string{
			"idx_ix_soft_unique_and_index_email unique",
			"ix_ix_soft_unique_and_index_email",
			"idx_ix_soft_unique_and_index_deleted_at",
		}},
		{reflect.TypeFor[ixUniqueDeletedAt](), []string{"idx_ix_unique_deleted_at_deleted_at unique", "ix_ix_unique_deleted_at_deleted_at"}},
	} {
		var got []string
		for _, ix := range indexesOf(t, c.typ) {
			name := ix.Name
			if ix.Unique {
				name += " unique"
			}
			got = append(got, name)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: indexes = %q, want %q", c.typ, got, c.want)
		}
	}
}

// Malformed quoting never panics the canonicaliser or the index paths that use
// it: an empty quoted identifier keeps its literal text as a token.
func TestCanonicalSQLEmptyQuotedIdentifier(t *testing.T) {
	for _, in := range []string{`x = (-"")`, `(-"") IS NULL`, `""(1)`, `x = "`, `x = (-")`, "x = (-``)", `x = (-[)`, `"`} {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("canonicalSQL(%q) panicked: %v", in, r)
				}
			}()
			_ = canonicalSQL(in, foldUnquoted)
			_ = samePredicate(in, `x IS NULL`, foldUnquoted)
			for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.MySQL} {
				_, _ = createIndexSQL(d, indexSpec{Name: "ix", Table: "t", Columns: []string{"x"}, Where: in})
			}
		}()
	}
	if got := canonicalSQL(`"" = 1`, foldUnquoted); got != `"" = 1` {
		t.Errorf(`canonicalSQL("" = 1) = %q, want the empty identifier kept as ""`, got)
	}
	if samePredicate(`"" IS NULL`, `x IS NULL`, foldUnquoted) {
		t.Error(`an empty quoted identifier compares equal to a column`)
	}
}

type ixMixed struct {
	ID        int64
	Code      string       `orm:"code,unique,index"`
	Owner     string       `gorm:"index:idx_owner_kind,priority:2;uniqueIndex:ux_owner_slug"`
	Kind      string       `gorm:"index:idx_owner_kind,priority:1"`
	Slug      string       `gorm:"uniqueIndex:ux_owner_slug;index"`
	Region    string       `gorm:"index:idx_live,class:UNIQUE,where:region <> ''"`
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (ixMixed) TableName() string { return "ix_mixed" }

// The resolved index list is unique indexes first, then plain ones, then the
// index soft delete implies, each group in declaration order; the field flags
// follow from it.
func TestResolveIndexesOrderAndFieldFlags(t *testing.T) {
	cases := []struct {
		typ          reflect.Type
		want, fields string
	}{
		{
			typ:    reflect.TypeFor[ixMixed](),
			want:   "ux_ix_mixed_code(code) unique live; ux_owner_slug(owner,slug) unique live; idx_live(region) unique where[region <> ''] live; ix_ix_mixed_code(code); idx_owner_kind(kind,owner); ix_ix_mixed_slug(slug); ix_ix_mixed_deleted_at(deleted_at) implied",
			fields: "code:unique,ix_ix_mixed_code owner:idx_owner_kind kind:idx_owner_kind slug:ix_ix_mixed_slug region:unique",
		},
		{
			typ:    reflect.TypeFor[ixUniqueAndIndex](),
			want:   "ux_ix_unique_and_index_name(name) unique",
			fields: "name:unique",
		},
		{
			typ:    reflect.TypeFor[ixTwoIndexes](),
			want:   "idx_a(owner); idx_b(owner,kind)",
			fields: "owner:idx_a kind:idx_b",
		},
		{
			typ:    reflect.TypeFor[ixSoftDeleteIndexed](),
			want:   "ix_ix_soft_indexed_deleted_at(deleted_at)",
			fields: "deleted_at:ix_ix_soft_indexed_deleted_at",
		},
	}
	for _, c := range cases {
		s, err := SchemaOfType(c.typ)
		if err != nil {
			t.Fatal(err)
		}
		var ixs, fields []string
		for _, ix := range s.Indexes {
			d := ix.Name + "(" + strings.Join(ix.Columns, ",") + ")"
			if ix.Unique {
				d += " unique"
			}
			if ix.Where != "" {
				d += " where[" + ix.Where + "]"
			}
			if ix.LiveRowsOnly {
				d += " live"
			}
			if ix.Implied {
				d += " implied"
			}
			ixs = append(ixs, d)
		}
		for _, f := range s.Fields {
			var flags []string
			if f.Unique {
				flags = append(flags, "unique")
			}
			if f.HasIndex {
				flags = append(flags, f.IndexName)
			}
			if len(flags) > 0 {
				fields = append(fields, f.Column+":"+strings.Join(flags, ","))
			}
		}
		if got := strings.Join(ixs, "; "); got != c.want {
			t.Errorf("%s indexes:\n got %s\nwant %s", c.typ, got, c.want)
		}
		if got := strings.Join(fields, " "); got != c.fields {
			t.Errorf("%s fields:\n got %s\nwant %s", c.typ, got, c.fields)
		}
	}
}

// canonicalSQL expands a top-level IN or BETWEEN only when its whole shape is
// recognised, and leaves every other spelling as written.
func TestCanonicalSQLComparisonEdges(t *testing.T) {
	cases := map[string]string{
		`x IN (1, 2)`:                   `x = 1 or x = 2`,
		`x NOT IN (1, 2)`:               `x <> 1 and x <> 2`,
		`x BETWEEN 1 AND 5`:             `x >= 1 and x <= 5`,
		`x NOT BETWEEN 1 AND 5`:         `x < 1 or x > 5`,
		`lower(x) IN ('a', 'b')`:        `lower(x) = 'a' or lower(x) = 'b'`,
		`(x + 1) BETWEEN f(1, 2) AND 5`: `(x + 1) >= f(1, 2) and (x + 1) <= 5`,
		`x IN (SELECT y FROM t)`:        `x in (select y from t)`,
		`x IN (1, (SELECT 2))`:          `x = 1 or x = (select 2)`,
		`x IN (1, 2) + 1`:               `x in (1, 2) + 1`,
		`x IN y`:                        `x in y`,
		`x IN ()`:                       `x in ()`,
		`x IN (1, , 2)`:                 `x in (1,, 2)`,
		`IN (1, 2)`:                     `in (1, 2)`,
		`NOT x IN (1, 2)`:               `not x in (1, 2)`,
		`x IS NOT NULL`:                 `x is not null`,
		`x BETWEEN 1`:                   `x between 1`,
		`x BETWEEN AND 5`:               `x between and 5`,
		`x BETWEEN 1 AND`:               `x between 1 and`,
		`x BETWEEN 'a' AND 'b' + 'c'`:   `x >= 'a' and x <= 'b' + 'c'`,
		`x BETWEEN (1 AND 2) AND 5`:     `x >= (1 and 2) and x <= 5`,
		`a LIKE 'x' IN (1)`:             `a like 'x' in 1`,
		`f(x IN (1, 2))`:                `f(x = 1 or x = 2)`,
		`x = 1`:                         `x = 1`,
	}
	for in, want := range cases {
		if got := canonicalSQL(in, foldUnquoted); got != want {
			t.Errorf("canonicalSQL(%q) = %q, want %q", in, got, want)
		}
	}
}

type ixCompositeBesideUnique struct {
	ID   int64
	Code string `gorm:"uniqueIndex:ux_code;index:ix_code_name,priority:1;index:ix_code"`
	Name string `gorm:"index:ix_code_name,priority:2"`
}

func (ixCompositeBesideUnique) TableName() string { return "ix_composite_beside_unique" }

// A unique index on a column stands in for the plain index on that column
// alone, not for a composite one that starts with it.
func TestIndexCompositePlainKeptBesideUnique(t *testing.T) {
	ixs := indexesOf(t, reflect.TypeFor[ixCompositeBesideUnique]())
	if ix := findIndex(ixs, "ix_code_name"); ix == nil || !slices.Equal(ix.Columns, []string{"code", "name"}) {
		t.Errorf("indexes = %+v, want ix_code_name over (code, name) kept", ixs)
	}
	if findIndex(ixs, "ix_code") != nil {
		t.Errorf("indexes = %+v, want no plain index on code beside its unique one", ixs)
	}
}

type ixNullable struct {
	Region  string       `orm:"region,pk"`
	Code    string       `orm:"code,pk,uniqueindex:ux_pk_part:1"`
	Slot    *int64       `orm:"slot,uniqueindex:ux_pk_part:2"`
	Rank    *int64       `orm:"rank,notnull,index:ix_rank_name:1"`
	Name    string       `orm:"name,index:ix_rank_name:2"`
	Expires sql.NullTime `gorm:"index:ix_expires,where:name <> ''"`
}

func (ixNullable) TableName() string { return "ix_nullable" }

// Each dialect's indexes over columns that can be NULL: SQL Server's unique one
// covers only the rows where every nullable column is set, never naming a
// primary-key column, and Postgres's columns whose field can hold NULL are NULLS
// FIRST, tagged notnull or not.
func TestIndexNullableColumnsPerDialect(t *testing.T) {
	s, err := SchemaOf[ixNullable]()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		d    dialect.Dialect
		want []string
	}{
		{sqlgen.SQLite, []string{
			`CREATE UNIQUE INDEX "ux_pk_part" ON "ix_nullable" ("code", "slot")`,
			`CREATE INDEX "ix_rank_name" ON "ix_nullable" ("rank", "name")`,
			`CREATE INDEX "ix_expires" ON "ix_nullable" ("expires") WHERE name <> ''`,
		}},
		{sqlgen.Postgres, []string{
			`CREATE UNIQUE INDEX "ux_pk_part" ON "ix_nullable" ("code", "slot" NULLS FIRST)`,
			`CREATE INDEX "ix_rank_name" ON "ix_nullable" ("rank" NULLS FIRST, "name")`,
			`CREATE INDEX "ix_expires" ON "ix_nullable" ("expires" NULLS FIRST) WHERE name <> ''`,
		}},
		{sqlgen.MSSQL, []string{
			`CREATE UNIQUE INDEX [ux_pk_part] ON [ix_nullable] ([code], [slot]) WHERE [slot] IS NOT NULL`,
			`CREATE INDEX [ix_rank_name] ON [ix_nullable] ([rank], [name])`,
			`CREATE INDEX [ix_expires] ON [ix_nullable] ([expires]) WHERE name <> ''`,
		}},
	} {
		got, err := indexSQL(s, c.d)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %v\n got %s\nwant %s", c.d.Name(), err, strings.Join(got, "\n     "), strings.Join(c.want, "\n     "))
		}
	}
}

// The difference of a superseded index names every part that differs, with both
// values, and nothing else.
func TestIndexDifference(t *testing.T) {
	base := indexSpec{Columns: []string{"a", "b"}, Nulls: []nullOrder{nullsLow, nullsHigh}}
	with := func(edit func(*indexSpec)) indexSpec {
		s := base
		edit(&s)
		return s
	}
	for _, c := range []struct {
		name string
		live indexSpec
		want string
	}{
		{"same", base, ""},
		{"columns", with(func(s *indexSpec) { s.Columns = []string{"a"} }), "columns: live (a), model (a, b)"},
		{"uniqueness", with(func(s *indexSpec) { s.Unique = true }), "uniqueness: live unique, model not unique"},
		{"predicate", with(func(s *indexSpec) { s.Where = "a > 0" }), "predicate: live a > 0, model none"},
		{"null order", with(func(s *indexSpec) { s.Nulls = []nullOrder{nullsHigh, nullsHigh} }),
			"NULL order: live (a NULLS LAST, b NULLS LAST), model (a NULLS FIRST, b NULLS LAST)"},
		{"null order of descending columns", with(func(s *indexSpec) {
			s.Desc, s.Nulls = []bool{true, true}, []nullOrder{nullsHigh, nullsLow}
		}), "direction and NULL order: live (a DESC NULLS FIRST, b DESC NULLS LAST), model (a NULLS FIRST, b NULLS LAST)"},
		{"direction", with(func(s *indexSpec) { s.Desc = []bool{false, true}; s.Nulls = nil }), "direction: live (a, b DESC), model (a NULLS FIRST, b NULLS LAST)"},
		{"no direction", with(func(s *indexSpec) { s.Desc = []bool{false, false} }), ""},
		{"unknown null order", with(func(s *indexSpec) { s.Nulls = []nullOrder{nullsUnknown, nullsUnknown} }), ""},
		{"no null order", with(func(s *indexSpec) { s.Nulls = nil }), ""},
		{"rule", with(func(s *indexSpec) { s.rules = []string{"prefix length a(10)", "prefix length b(5)"} }),
			"uniqueness: live with prefix length a(10) and prefix length b(5), model without"},
		{"uniqueness and predicate", with(func(s *indexSpec) { s.Unique, s.Where = true, "a > 0" }),
			"uniqueness: live unique, model not unique; predicate: live a > 0, model none"},
	} {
		if got := indexDifference(c.live, base, foldAll); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
