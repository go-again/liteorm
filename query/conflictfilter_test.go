package query

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

type claim struct {
	Key  string    `orm:"key,pk"`
	Hash string    `orm:"hash"`
	Ver  int64     `orm:"ver"`
	Tags []string  `orm:"tags,codec:json"`
	Last time.Time `orm:"last,codec:unixtime"`
}

func (claim) TableName() string { return "claims" }

type claimOwner struct {
	ID  int64  `orm:"id,pk"`
	Key string `orm:"key"`
}

func (claimOwner) TableName() string { return "owners" }

// TestConflictFilterSQL: the conditions of an upsert go where each dialect takes them,
// every column names its row, and the arguments are in the order of the text.
func TestConflictFilterSQL(t *testing.T) {
	ctx := context.Background()
	hash, ver, key := Col[string]("hash"), Col[int64]("ver"), Col[string]("key")
	at := time.Unix(100, 0)
	owners := func(s liteorm.Session) *SelectBuilder[claimOwner] { return Select[claimOwner](s).Project("1") }
	// $row is the existing row and $new the proposed one; the numbers are left out.
	for name, c := range map[string]struct {
		filter func(s liteorm.Session) []Predicate
		want   string
		args   []any
	}{
		"one":         {func(liteorm.Session) []Predicate { return []Predicate{ver.Lt(5)} }, `$row."ver" < ?`, []any{int64(5)}},
		"two":         {func(liteorm.Session) []Predicate { return []Predicate{ver.Lt(5), hash.IsNull()} }, `$row."ver" < ? AND $row."hash" IS NULL`, []any{int64(5)}},
		"qualified":   {func(liteorm.Session) []Predicate { return []Predicate{ver.Of("claims").Eq(5)} }, `$row."ver" = ?`, []any{int64(5)}},
		"not or list": {func(liteorm.Session) []Predicate { return []Predicate{Not(Or(ver.In(1, 2), key.EqCol(hash)))} }, `NOT (($row."ver" IN (?, ?) OR $row."key" = $row."hash"))`, []any{int64(1), int64(2)}},
		"codecs": {func(liteorm.Session) []Predicate {
			return []Predicate{Col[[]string]("tags").Eq([]string{"a"}), Col[time.Time]("last").Lt(at)}
		},
			`$row."tags" = ? AND $row."last" < ?`, []any{`["a"]`, int64(100)}},
		"raw": {func(liteorm.Session) []Predicate {
			return []Predicate{RawPredicate("? < ? OR ? IN ?", ver, ver.Proposed(), hash, []string{"x", "y"})}
		}, `($row."ver" < $new."ver" OR $row."hash" IN (?, ?))`, []any{"x", "y"}},
		"exists": {func(s liteorm.Session) []Predicate {
			return []Predicate{NotExists(owners(s).Filter(key.EqCol(key.Of("claims")), Col[int64]("id").Gt(7)))}
		}, `NOT EXISTS (SELECT 1 FROM "owners" WHERE "key" = $row."key" AND "id" > ?)`, []any{int64(7)}},
		"exists proposed": {func(s liteorm.Session) []Predicate {
			return []Predicate{Exists(owners(s).Where("owners.key = ?", key.Proposed()))}
		}, `EXISTS (SELECT 1 FROM "owners" WHERE owners.key = $new."key")`, nil},
		// The inner query reads the table itself, which hides the row outside.
		"own table": {func(s liteorm.Session) []Predicate {
			return []Predicate{key.InQuery(Select[claim](s).Project("max(hash)").Filter(ver.Of("claims").Gt(3)))}
		}, `$row."key" IN (SELECT max(hash) FROM "claims" WHERE "claims"."ver" > ?)`, []any{int64(3)}},
	} {
		for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MSSQL} {
			f := &fakeSession{d: d, affected: 1, result: func(string, []any) *fakeRows { return &fakeRows{data: [][]any{{"k"}}, cols: []string{"key"}} }}
			oc := OnConflict("key").DoUpdate("hash").Set(ver.Inc(9)).Filter(c.filter(f)...)
			if err := NewRepo[claim](f).Upsert(ctx, &claim{Key: "k", Last: at}, oc); err != nil {
				t.Errorf("%s, %s: %v", name, d.Name(), err)
				continue
			}
			row, proposed, before, after := `"claims"`, "EXCLUDED", ` DO UPDATE SET "hash" = EXCLUDED."hash", "ver" = "claims"."ver" + ? WHERE `, ""
			args := append([]any{int64(9)}, c.args...)
			if d.Features().Has(dialect.FeatMerge) {
				row, proposed, before, after = "tgt", "src", " WHEN MATCHED AND ", ` THEN UPDATE SET tgt."hash" = src."hash", tgt."ver" = tgt."ver" + ? WHEN NOT MATCHED `
				args = append(append([]any{}, c.args...), int64(9))
			}
			want := before + strings.NewReplacer("$row", row, "$new", proposed).Replace(c.want) + after
			q, n := f.queries[0], 0
			// The placeholders are numbered in the order of the text.
			for _, p := range []string{"$", "@p"} {
				for strings.Contains(q, p+string(rune('1'+n))) && n < 9 {
					q = strings.Replace(q, p+string(rune('1'+n)), "?", 1)
					n++
				}
			}
			q = strings.NewReplacer("[", `"`, "]", `"`).Replace(q)
			if !strings.Contains(q, want) || after == "" && !strings.HasSuffix(q, want) {
				t.Errorf("%s, %s:\n got %s\nwant %s", name, d.Name(), q, want)
			}
			if got := f.args[0][5:]; !reflect.DeepEqual(got, args) {
				t.Errorf("%s, %s: args %#v, want %#v", name, d.Name(), got, args)
			}
		}
	}
}

// TestConflictFilterRefused: what Filter can't do fails before anything runs.
func TestConflictFilterRefused(t *testing.T) {
	ctx := context.Background()
	ver, base := Col[int64]("ver"), OnConflict("key").DoUpdate("hash")
	old := ver.Lt(5)
	for name, c := range map[string]struct {
		oc   func(s liteorm.Session) OnConflictSpec
		want string
		is   error
	}{
		"nothing after":   {func(liteorm.Session) OnConflictSpec { return base.Filter(old).DoNothing() }, "DoNothing updates none", nil},
		"nothing before":  {func(liteorm.Session) OnConflictSpec { return base.DoNothing().Filter(old) }, "DoNothing updates none", nil},
		"no condition":    {func(liteorm.Session) OnConflictSpec { return base.Filter() }, "every row meets", ErrUnfilteredWrite},
		"empty and":       {func(liteorm.Session) OnConflictSpec { return base.Filter(And()) }, "every row meets", ErrUnfilteredWrite},
		"not in nothing":  {func(liteorm.Session) OnConflictSpec { return base.Filter(ver.NotIn()) }, "every row meets", ErrUnfilteredWrite},
		"unset":           {func(liteorm.Session) OnConflictSpec { return base.Filter(old, Predicate{}) }, "without a condition", nil},
		"unknown column":  {func(liteorm.Session) OnConflictSpec { return base.Filter(Col[int]("nope").Eq(1)) }, `unknown column "nope"`, nil},
		"unknown raw":     {func(liteorm.Session) OnConflictSpec { return base.Filter(RawPredicate("? = 1", Col[int]("nope"))) }, `unknown column "nope"`, nil},
		"wrong type":      {func(liteorm.Session) OnConflictSpec { return base.Filter(Col[string]("ver").Eq("x")) }, "is a int64 field", nil},
		"other table raw": {func(liteorm.Session) OnConflictSpec { return base.Filter(RawPredicate("? = 1", ver.Of("other"))) }, `of "other"`, nil},
		"column in a subquery": {func(s liteorm.Session) OnConflictSpec {
			return base.Filter(Exists(Select[claimOwner](s).Filter(RawPredicate("id = ?", ver))))
		}, "doesn't say of which row", nil},
	} {
		for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MSSQL} {
			f := &fakeSession{d: d, affected: 1}
			err := NewRepo[claim](f).Upsert(ctx, &claim{Key: "k"}, c.oc(f))
			if err == nil || !strings.Contains(err.Error(), c.want) || c.is != nil && !errors.Is(err, c.is) {
				t.Errorf("%s, %s: %v; want %q", name, d.Name(), err, c.want)
			}
			if len(f.queries) != 0 {
				t.Errorf("%s, %s: ran %q", name, d.Name(), f.queries)
			}
		}
	}

	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MSSQL, sqlgen.MySQL} {
		f := &fakeSession{d: d, affected: 1}
		repo := NewRepo[claim](f)
		err := repo.UpsertMany(ctx, []claim{{Key: "a"}, {Key: "b"}}, base.Filter(old))
		if d == sqlgen.MySQL {
			if !errors.Is(err, liteorm.ErrUnsupported) {
				t.Errorf("mysql, many: %v; want ErrUnsupported", err)
			}
			if err = repo.Upsert(ctx, &claim{Key: "a"}, base.Filter(old)); !errors.Is(err, liteorm.ErrUnsupported) {
				t.Errorf("mysql: %v; want ErrUnsupported", err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "takes no Filter") {
			t.Errorf("%s, many: %v", d.Name(), err)
		}
		if len(f.queries) != 0 {
			t.Errorf("%s: ran %q", d.Name(), f.queries)
		}
	}
}

// TestConflictFilterCopies: two specs built from one don't share their conditions, and
// repeated calls add up.
func TestConflictFilterCopies(t *testing.T) {
	ver := Col[int64]("ver")
	base := OnConflict("key").Filter(ver.Gt(1))
	first, second := base.Filter(ver.Gt(2)), base.Filter(ver.Gt(3))
	for oc, want := range map[*OnConflictSpec]int64{&first: 2, &second: 3} {
		where, err := oc.where(reflect.TypeFor[claim](), "claims", sqlgen.SQLite)
		if err != nil || len(where) != 2 || where[1].Args[0] != want {
			t.Errorf("%+v, %v; want two conditions, the last with %d", where, err, want)
		}
	}
}

// TestConflictFilterLeavesRow: a row that the conditions leave alone is ErrNoRows, whether
// the statement returns rows or a count.
func TestConflictFilterLeavesRow(t *testing.T) {
	type counted struct {
		ID  int64
		Key string
		Ver int64
	}
	ctx, old := context.Background(), Col[int64]("ver").Lt(5)
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MSSQL} {
		f := &fakeSession{d: d}
		if err := NewRepo[claim](f).Upsert(ctx, &claim{Key: "k"}, OnConflict("key").Filter(old)); !errors.Is(err, liteorm.ErrNoRows) {
			t.Errorf("%s, a key of its own: %v; want ErrNoRows", d.Name(), err)
		}
		v := counted{ID: 77, Key: "k"}
		if err := NewRepo[counted](f).Upsert(ctx, &v, OnConflict("key").Filter(old)); !errors.Is(err, liteorm.ErrNoRows) || v.ID != 77 {
			t.Errorf("%s, a generated key: %v, id %d; want ErrNoRows and 77", d.Name(), err, v.ID)
		}
	}
}
