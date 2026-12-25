package conformance_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// nbBytes is a slice of bytes, and nbSecret one whose Value returns nil bytes, or an
// untyped nil, for NULL.
type (
	nbBytes  []byte
	nbSecret struct{ b []byte }
	nbNone   struct{ b []byte }
)

func (s nbSecret) Value() (driver.Value, error) { return s.b, nil }
func (s *nbSecret) Scan(src any) error          { s.b, _ = src.([]byte); return nil }

func (s nbNone) Value() (driver.Value, error) {
	if s.b == nil {
		return nil, nil
	}
	return s.b, nil
}
func (s *nbNone) Scan(src any) error { s.b, _ = src.([]byte); return nil }

// nbRow has a field of each kind that has a NULL and is stored as bytes.
type nbRow struct {
	ID       int64            `orm:"id,pk,noauto"`
	Name     string           `orm:"name,size:40"`
	Plain    []byte           `orm:"plain"`
	Named    nbBytes          `orm:"named"`
	Pointer  *[]byte          `orm:"pointer"`
	NamedPtr *nbBytes         `orm:"named_ptr"`
	Wrapped  sql.Null[[]byte] `orm:"wrapped"`
	WrapName sql.Null[nbBytes]
	Sized    *[]byte         `orm:"sized,size:16"`
	Generic  *string         `orm:"generic,type:bytes"`
	Coded    *map[string]int `orm:"coded,codec:gob"`
	Secret   nbSecret        `orm:"secret,type:bytes"`
	SecretP  *nbSecret       `orm:"secret_p,type:bytes"`
	None     nbNone          `orm:"none,type:bytes"`
}

func (nbRow) TableName() string { return "nb_rows" }

var nbColumns = []string{"plain", "named", "pointer", "named_ptr", "wrapped", "wrap_name", "sized", "generic", "coded", "secret", "secret_p", "none"}

// nbFull is a row with a value in every column but generic, since SQL Server takes no
// string for a column of bytes.
func nbFull(id int64) nbRow {
	b, n, c := []byte{0, 1}, nbBytes{2, 0xff}, map[string]int{"a": 1}
	return nbRow{
		ID: id, Name: "full", Plain: b, Named: n, Pointer: &b, NamedPtr: &n, Wrapped: sql.Null[[]byte]{V: b, Valid: true},
		WrapName: sql.Null[nbBytes]{V: n, Valid: true}, Sized: &b, Coded: &c,
		Secret: nbSecret{b}, SecretP: &nbSecret{b}, None: nbNone{b},
	}
}

// nbNulls checks that the rows with ids have NULL in every column of bytes, or a value
// in every one.
func nbNulls(t *testing.T, db *liteorm.DB, want bool, ids ...int64) {
	t.Helper()
	for _, col := range nbColumns {
		if col == "generic" && !want {
			continue
		}
		pred := query.Col[any](col).IsNotNull()
		if want {
			pred = query.Col[any](col).IsNull()
		}
		n, err := query.Select[nbRow](db).Filter(query.Col[int64]("id").In(ids...), pred).Count(context.Background())
		if err != nil || n != int64(len(ids)) {
			t.Errorf("%s: %d rows with NULL %t, %v; want %d", col, n, want, err, len(ids))
		}
	}
}

// TestNullBinary: NULL reaches a column of bytes from every field that has one, on
// every path a value takes to a parameter.
func TestNullBinary(t *testing.T) {
	ctx := context.Background()
	id := query.Col[int64]("id")
	// A comparison with NULL finds nothing, so it only must not fail.
	none := func(n int64, err error) error {
		if err == nil && n != 0 {
			t.Errorf("a comparison with NULL finds %d rows", n)
		}
		return err
	}
	paths := []struct {
		name string
		run  func(db *liteorm.DB, repo *orm.Repo[nbRow]) error
	}{
		{"Create", func(_ *liteorm.DB, repo *orm.Repo[nbRow]) error { return repo.Create(ctx, &nbRow{ID: 3}) }},
		{"CreateInBatches mixed", func(_ *liteorm.DB, repo *orm.Repo[nbRow]) error {
			f := nbFull(4)
			return repo.CreateInBatches(ctx, []*nbRow{{ID: 3}, &f}, 10)
		}},
		{"Save", func(_ *liteorm.DB, repo *orm.Repo[nbRow]) error { return repo.Save(ctx, &nbRow{ID: 1}) }},
		{"Update", func(_ *liteorm.DB, repo *orm.Repo[nbRow]) error { return repo.Update(ctx, &nbRow{ID: 1}) }},
		{"Upsert new", func(_ *liteorm.DB, repo *orm.Repo[nbRow]) error {
			return repo.Upsert(ctx, &nbRow{ID: 3}, query.OnConflict("id"))
		}},
		{"Upsert existing", func(_ *liteorm.DB, repo *orm.Repo[nbRow]) error {
			return repo.Upsert(ctx, &nbRow{ID: 1}, query.OnConflict("id"))
		}},
		{"UpsertInBatches mixed", func(_ *liteorm.DB, repo *orm.Repo[nbRow]) error {
			f := nbFull(4)
			return repo.UpsertInBatches(ctx, []*nbRow{{ID: 1}, {ID: 3}, &f}, query.OnConflict("id"), 10)
		}},
		{"query Insert", func(db *liteorm.DB, _ *orm.Repo[nbRow]) error {
			return query.NewRepo[nbRow](db).Insert(ctx, &nbRow{ID: 3})
		}},
		{"query InsertMany", func(db *liteorm.DB, _ *orm.Repo[nbRow]) error {
			return query.NewRepo[nbRow](db).InsertMany(ctx, []nbRow{{ID: 3}, nbFull(4)})
		}},
		{"Set", func(db *liteorm.DB, _ *orm.Repo[nbRow]) error {
			_, err := query.Update[nbRow](db).Set(
				query.Col[[]byte]("plain").To(nil), query.Col[nbBytes]("named").To(nil), query.Col[*[]byte]("pointer").To(nil),
				query.Col[*nbBytes]("named_ptr").To(nil), query.Col[sql.Null[[]byte]]("wrapped").To(sql.Null[[]byte]{}),
				query.Col[any]("wrap_name").To(nil), query.Col[any]("sized").To((*[]byte)(nil)), query.Col[*string]("generic").To(nil),
				query.Col[*map[string]int]("coded").To(nil), query.Col[nbSecret]("secret").To(nbSecret{}),
				query.Col[*nbSecret]("secret_p").To(nil), query.Col[nbNone]("none").To(nbNone{}),
			).Filter(id.Eq(1)).Exec(ctx)
			return err
		}},
		{"SQL of the caller", func(db *liteorm.DB, _ *orm.Repo[nbRow]) error {
			args := []any{[]byte(nil), nbBytes(nil), (*[]byte)(nil), (*nbBytes)(nil), sql.Null[[]byte]{}, sql.Null[nbBytes]{}, (*[]byte)(nil), nbSecret{}}
			var set strings.Builder
			for i, col := range []string{"plain", "named", "pointer", "named_ptr", "wrapped", "wrap_name", "sized", "secret"} {
				set.Write(append(db.Dialect().AppendPlaceholder([]byte(col+" = "), i+1), ", "...))
			}
			_, err := db.ExecContext(ctx, "UPDATE nb_rows SET "+set.String()+"generic = NULL, coded = NULL, secret_p = NULL, none = NULL WHERE id = 1", args...)
			return err
		}},
		{"comparisons", func(db *liteorm.DB, _ *orm.Repo[nbRow]) error {
			for _, p := range []query.Predicate{
				query.Col[*[]byte]("pointer").Eq(nil), query.Col[sql.Null[[]byte]]("wrapped").Eq(sql.Null[[]byte]{}),
				query.Col[nbSecret]("secret").Eq(nbSecret{}), query.Col[nbNone]("none").Gt(nbNone{}), query.Col[*nbBytes]("named_ptr").Eq(nil),
			} {
				if err := none(query.Select[nbRow](db).Filter(p).Count(ctx)); err != nil {
					return err
				}
			}
			return nil
		}},
	}
	nulled := map[string][]int64{
		"Create": {3}, "CreateInBatches mixed": {3}, "Save": {1}, "Update": {1}, "Upsert new": {3}, "Upsert existing": {1},
		"UpsertInBatches mixed": {1, 3}, "query Insert": {3}, "query InsertMany": {3}, "Set": {1}, "SQL of the caller": {1},
	}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "nb_rows")
			t.Cleanup(func() { dropTables(t, b.db, "nb_rows") })
			if err := orm.AutoMigrate[nbRow](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			repo := orm.NewRepo[nbRow](b.db)
			for _, p := range paths {
				t.Run(p.name, func(t *testing.T) {
					if _, err := query.Delete[nbRow](b.db).Filter(id.Gt(0)).Exec(ctx); err != nil {
						t.Fatal(err)
					}
					for i := range int64(2) {
						f := nbFull(i + 1)
						if err := repo.Create(ctx, &f); err != nil {
							t.Fatal(err)
						}
					}
					if err := p.run(b.db, repo); err != nil {
						t.Fatal(err)
					}
					if ids := nulled[p.name]; ids != nil {
						nbNulls(t, b.db, true, ids...)
					}
					nbNulls(t, b.db, false, 2)
				})
			}
		})
	}
}

type nbDeclared struct {
	ID     int64   `orm:"id,pk,noauto"`
	Fixed  *[]byte `orm:"fixed,type:binary(4)"`
	Image  *[]byte `orm:"image,type:image"`
	Text   *[]byte `orm:"text_col,type:text"`
	Secret nbNone  `orm:"secret,type:varbinary(max)"`
}

func (nbDeclared) TableName() string { return "nb_declared" }

// TestNullBinaryDeclared: the type a field declares decides, also when it isn't one of
// bytes.
func TestNullBinaryDeclared(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		if b.id != conformance.BackendMSSQL {
			continue
		}
		dropTables(t, b.db, "nb_declared")
		t.Cleanup(func() { dropTables(t, b.db, "nb_declared") })
		if err := orm.AutoMigrate[nbDeclared](ctx, b.db); err != nil {
			t.Fatal(err)
		}
		repo := orm.NewRepo[nbDeclared](b.db)
		if err := repo.Create(ctx, &nbDeclared{ID: 1}); err != nil {
			t.Fatal(err)
		}
		if err := repo.Update(ctx, &nbDeclared{ID: 1}); err != nil {
			t.Fatal(err)
		}
	}
}
