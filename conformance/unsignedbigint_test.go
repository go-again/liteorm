package conformance_test

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect/mysql"
	"liteorm.org/gen"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type (
	ubCount uint64

	// ubSerial converts itself to a number no driver.Value holds.
	ubSerial struct{ n uint64 }

	ubOwner struct {
		ID     uint64           `orm:"id,pk,noauto,type:bigint unsigned"`
		N      uint64           `orm:"n,type:BIGINT(20) UNSIGNED"`
		Ptr    *uint64          `orm:"ptr,type:bigint unsigned"`
		Null   sql.Null[uint64] `orm:"null_n,type:bigint unsigned"`
		Named  ubCount          `orm:"named,type:bigint unsigned zerofill"`
		Serial ubSerial         `orm:"serial_n,type:bigint unsigned"`
		Uniq   uint64           `orm:"uniq,unique,type:bigint unsigned"`
		Items  []ubItem         `orm:"fk:owner_id"`
		Tags   []ubTag          `orm:"m2m:ub_owner_tags"`
	}
	ubItem struct {
		ID      int64    `orm:"id,pk"`
		OwnerID uint64   `orm:"owner_id,type:bigint unsigned"`
		Owner   *ubOwner `orm:"fk:owner_id"`
	}
	ubTag struct {
		ID   uint64 `orm:"id,pk,noauto,type:bigint unsigned"`
		Name string `orm:"name"`
	}
	// ubPlain says nothing of the type of its column.
	ubPlain struct {
		ID uint64 `orm:"id,pk,noauto"`
		N  uint64 `orm:"n"`
	}
	ubSigned struct {
		ID uint64 `orm:"id,pk,noauto,type:bigint"`
		N  uint64 `orm:"n,type:bigint"`
	}
)

func (ubOwner) TableName() string { return "ub_owners" }
func (ubItem) TableName() string  { return "ub_items" }
func (ubTag) TableName() string   { return "ub_tags" }
func (ubPlain) TableName() string { return "ub_plain" }
func (ubSigned) TableName() string {
	return "ub_signed"
}

func (s ubSerial) Value() (driver.Value, error) { return s.n, nil }
func (s *ubSerial) Scan(src any) error {
	var n sql.Null[uint64]
	err := n.Scan(src)
	s.n = n.V
	return err
}

func ubRow(id uint64) ubOwner {
	return ubOwner{ID: id, N: id, Ptr: &id, Null: sql.Null[uint64]{V: id, Valid: true}, Named: ubCount(id), Serial: ubSerial{id}, Uniq: id}
}

// unsignedBackends are the live backends whose BIGINT has an unsigned form.
func unsignedBackends(t *testing.T) []liveDB {
	t.Helper()
	var out []liveDB
	for _, b := range liveBackends(t) {
		if b.id == conformance.BackendMySQL || b.id == conformance.BackendMariaDB {
			out = append(out, b)
		}
	}
	if len(out) == 0 {
		t.Skip("set LITEORM_MYSQL_DSN or LITEORM_MARIADB_DSN to run the BIGINT UNSIGNED scenario")
	}
	return out
}

// TestUnsignedBigInt: a column declared BIGINT UNSIGNED takes each of its values through
// every way of writing and comparing it.
func TestUnsignedBigInt(t *testing.T) {
	const most, high = uint64(math.MaxUint64), uint64(math.MaxInt64 + 1)
	for _, b := range unsignedBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx, db := t.Context(), b.db
			tables := []string{"ub_owner_tags", "ub_items", "ub_tags", "ub_owners"}
			dropTables(t, db, tables...)
			t.Cleanup(func() { dropTables(t, db, tables...) })
			if err := orm.AutoMigrateAll(ctx, db, []any{ubTag{}, ubOwner{}, ubItem{}}); err != nil {
				t.Fatal(err)
			}
			repo, plain := orm.NewRepo[ubOwner](db), query.NewRepo[ubOwner](db)
			clear := func() {
				t.Helper()
				execAll(t, db, "DELETE FROM ub_owner_tags", "DELETE FROM ub_items", "DELETE FROM ub_tags", "DELETE FROM ub_owners")
			}
			stored := func(want uint64) {
				t.Helper()
				var got []string
				rows, err := query.Raw[string](ctx, db, "SELECT CONCAT_WS(',', id, n, ptr, null_n, named + 0, serial_n, uniq) FROM ub_owners")
				got = append(got, rows...)
				w := strings.TrimSuffix(strings.Repeat(fmt.Sprint(want)+",", 7), ",")
				if err != nil || !reflect.DeepEqual(got, []string{w}) {
					t.Errorf("stored %q, %v; want %s", got, err, w)
				}
			}
			for _, n := range []uint64{1, math.MaxInt64, high, most} {
				for _, w := range []struct {
					name  string
					write func(v *ubOwner) error
				}{
					{"Create", func(v *ubOwner) error { return repo.Create(ctx, v) }},
					{"CreateMany", func(v *ubOwner) error { return repo.CreateMany(ctx, []*ubOwner{v}, 10) }},
					{"CreateIfAbsent", func(v *ubOwner) error { _, err := repo.CreateIfAbsent(ctx, v, "id"); return err }},
					{"Insert", func(v *ubOwner) error { return plain.Insert(ctx, v) }},
					{"InsertMany", func(v *ubOwner) error { return plain.InsertMany(ctx, []ubOwner{*v}) }},
					{"Upsert", func(v *ubOwner) error { return repo.Upsert(ctx, v, query.OnConflict("id")) }},
					{"UpsertMany", func(v *ubOwner) error { return plain.UpsertMany(ctx, []ubOwner{*v}, query.OnConflict("id")) }},
				} {
					clear()
					v := ubRow(n)
					if err := w.write(&v); err != nil {
						t.Errorf("%s of %d: %v", w.name, n, err)
						continue
					}
					stored(n)
				}

				for _, w := range []struct {
					name  string
					write func(v *ubOwner) error
				}{
					{"Save", func(v *ubOwner) error { return repo.Save(ctx, v) }},
					{"Update", func(v *ubOwner) error { return repo.Update(ctx, v) }},
					{"UpdateOnly", func(v *ubOwner) error {
						return repo.UpdateOnly(ctx, v, "n", "ptr", "null_n", "named", "serial_n", "uniq")
					}},
					{"query Update", func(v *ubOwner) error { return plain.Update(ctx, v) }},
					{"Upsert of a stored row", func(v *ubOwner) error { return repo.Upsert(ctx, v, query.OnConflict("id")) }},
					{"Set", func(v *ubOwner) error {
						_, err := query.Update[ubOwner](db).Set(query.Col[uint64]("n").To(v.N), query.Col[*uint64]("ptr").To(v.Ptr), query.Col[uint64]("null_n").To(v.Null.V),
							query.Col[ubCount]("named").To(v.Named), query.Col[ubSerial]("serial_n").To(v.Serial), query.Col[uint64]("uniq").To(v.Uniq)).Filter(query.Col[uint64]("id").Eq(v.ID)).Exec(ctx)
						return err
					}},
				} {
					clear()
					execAll(t, db, fmt.Sprintf("INSERT INTO ub_owners (id, n, named, serial_n, uniq) VALUES (%d, 5, 5, 5, 5)", n))
					v := ubRow(n)
					if err := w.write(&v); err != nil {
						t.Errorf("%s of %d: %v", w.name, n, err)
						continue
					}
					stored(n)
				}

				clear()
				execAll(t, db, "INSERT INTO ub_owners (id, n, ptr, null_n, named, serial_n, uniq) VALUES ("+strings.TrimSuffix(strings.Repeat(fmt.Sprint(n)+",", 7), ",")+")")
				if got, err := repo.Get(ctx, n); err != nil || !reflect.DeepEqual(got, ubRow(n)) {
					t.Errorf("Get(%d) = %+v, %v", n, got, err)
				}
				if got, err := repo.GetMany(ctx, n, uint64(3)); err != nil || len(got) != 1 {
					t.Errorf("GetMany(%d) = %+v, %v", n, got, err)
				}
				col := query.Col[uint64]("n")
				for name, p := range map[string]query.Predicate{
					"Eq": col.Eq(n), "In": col.In(3, n), "both ends": query.And(col.Ge(n), col.Le(n)), "Gte": col.Ge(n), "Lte": col.Le(n), "NotIn": query.Not(col.In(n)),
					"a pointer's column": query.Col[uint64]("ptr").Eq(n), "a named type": query.Col[ubCount]("named").Eq(ubCount(n)), "a Valuer": query.Col[ubSerial]("serial_n").Eq(ubSerial{n}),
				} {
					want := int64(1)
					if name == "NotIn" {
						want = 0
					}
					if got, err := query.Select[ubOwner](db).Filter(p).Count(ctx); err != nil || got != want {
						t.Errorf("%s of %d finds %d rows, %v; want %d", name, n, got, err, want)
					}
				}
				item := ubItem{OwnerID: n}
				if err := orm.NewRepo[ubItem](db).Create(ctx, &item); err != nil {
					t.Errorf("a child of %d: %v", n, err)
				}
				owner, tag := ubRow(n), ubTag{ID: n, Name: "t"}
				if err := orm.NewRepo[ubTag](db).Create(ctx, &tag); err != nil {
					t.Errorf("a tag %d: %v", n, err)
				}
				tags, err := orm.AssociationOf[ubOwner, ubTag](db, &owner, "Tags")
				if err == nil {
					err = tags.Attach(ctx, &tag)
				}
				if err != nil {
					t.Errorf("Attach of %d: %v", n, err)
				}
				if got, err := repo.Preload("Items").Preload("Tags").Find(ctx); err != nil || len(got) != 1 || len(got[0].Items) != 1 || len(got[0].Tags) != 1 || got[0].Tags[0].ID != n {
					t.Errorf("Preload of %d = %+v, %v", n, got, err)
				}
				if got, err := orm.NewRepo[ubItem](db).Preload("Owner").Find(ctx); err != nil || len(got) != 1 || got[0].Owner == nil || got[0].Owner.ID != n {
					t.Errorf("Preload of the owner %d = %+v, %v", n, got, err)
				}
				if err := tags.Detach(ctx, &tag); err != nil {
					t.Errorf("Detach of %d: %v", n, err)
				}
				if left, err := tags.Count(ctx); err != nil || left != 0 {
					t.Errorf("%d tags are left of %d, %v", left, n, err)
				}
				execAll(t, db, "DELETE FROM ub_items")
				if err := repo.Delete(ctx, &owner); err != nil {
					t.Errorf("Delete(%d): %v", n, err)
				}
			}
		})
	}
}

// TestUnsignedBigIntKeys: a counter past math.MaxInt64 gives its keys, which are walked in
// batches, refer to rows created together and are written with interpolated parameters too.
func TestUnsignedBigIntKeys(t *testing.T) {
	type ubCounted struct {
		ID   uint64 `orm:"id,pk,type:bigint unsigned"`
		Name string `orm:"name"`
	}
	const first = uint64(math.MaxInt64 - 1)
	for _, b := range unsignedBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx, db := t.Context(), b.db
			dsn := map[conformance.BackendID]string{conformance.BackendMySQL: "LITEORM_MYSQL_DSN", conformance.BackendMariaDB: "LITEORM_MARIADB_DSN"}[b.id]
			interpolated, err := mysql.Open(ctx, os.Getenv(dsn)+"&interpolateParams=true")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = interpolated.Close() }()
			tables := []string{"ub_owner_tags", "ub_items", "ub_tags", "ub_owners", "ub_counted"}
			dropTables(t, db, tables...)
			t.Cleanup(func() { dropTables(t, db, tables...) })
			if err := orm.AutoMigrateAll(ctx, db, []any{ubCounted{}, ubTag{}, ubOwner{}, ubItem{}}); err != nil {
				t.Fatal(err)
			}
			execAll(t, db, fmt.Sprintf("ALTER TABLE ub_counted AUTO_INCREMENT = %d", first))
			for i, sess := range []*liteorm.DB{db, interpolated, db} {
				v := ubCounted{Name: "n"}
				if err := orm.NewRepo[ubCounted](sess).Create(ctx, &v); err != nil || v.ID != first+uint64(i) {
					t.Errorf("Create gave the key %d, %v; want %d", v.ID, err, first+uint64(i))
				}
				v.Name = "changed"
				if err := orm.NewRepo[ubCounted](sess).Save(ctx, &v); err != nil {
					t.Errorf("Save of %d: %v", v.ID, err)
				}
			}
			batch := []*ubCounted{{Name: "changed"}, {Name: "changed"}}
			if err := orm.NewRepo[ubCounted](db).CreateMany(ctx, batch, 10); err != nil {
				t.Error(err)
			}
			var ids []uint64
			if err := orm.NewRepo[ubCounted](db).Filter(query.Col[string]("name").Eq("changed")).FindInBatches(ctx, 2, func(rows []ubCounted) error {
				for _, r := range rows {
					ids = append(ids, r.ID)
				}
				return nil
			}); err != nil {
				t.Error(err)
			}
			if want := []uint64{first, first + 1, first + 2, first + 3, first + 4}; !reflect.DeepEqual(ids, want) {
				t.Errorf("the batches have %d, want %d", ids, want)
			}

			owner := ubRow(math.MaxUint64)
			owner.Items, owner.Tags = []ubItem{{}, {}}, []ubTag{{ID: math.MaxUint64 - 1, Name: "a"}, {ID: 7, Name: "b"}}
			if err := orm.NewRepo[ubTag](interpolated).CreateMany(ctx, []*ubTag{&owner.Tags[0], &owner.Tags[1]}, 10); err != nil {
				t.Fatal(err)
			}
			if err := orm.NewRepo[ubOwner](interpolated).CreateWithRelations(ctx, &owner); err != nil {
				t.Fatal(err)
			}
			got, err := orm.NewRepo[ubOwner](db).Preload("Items").Preload("Tags").Get(ctx, owner.ID)
			if err != nil || len(got.Items) != 2 || got.Items[1].OwnerID != owner.ID || len(got.Tags) != 2 {
				t.Errorf("created with relations: %+v, %v", got, err)
			}
			tags, err := orm.AssociationOf[ubOwner, ubTag](db, &owner, "Tags")
			if err == nil {
				err = tags.Replace(ctx, &owner.Tags[0])
			}
			if err != nil {
				t.Errorf("Replace: %v", err)
			}
			if left, err := tags.Count(ctx); err != nil || left != 1 {
				t.Errorf("after Replace there are %d tags, %v", left, err)
			}
		})
	}
}

// TestUnsignedBigIntRefusedElsewhere: a number a signed column can't hold is refused where
// LiteORM can't tell that the column is an unsigned one, since a server without strict mode
// stores another number for it.
func TestUnsignedBigIntRefusedElsewhere(t *testing.T) {
	const n = uint64(math.MaxInt64 + 1)
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx, db := t.Context(), b.db
			tables := []string{"ub_plain", "ub_signed"}
			dropTables(t, db, tables...)
			t.Cleanup(func() { dropTables(t, db, tables...) })
			if err := orm.AutoMigrateAll(ctx, db, []any{ubPlain{}, ubSigned{}}); err != nil {
				t.Fatal(err)
			}
			mark := string(db.Dialect().AppendPlaceholder(nil, 1))
			_, raw := db.Exec(ctx, "INSERT INTO ub_plain (id, n) VALUES (1, "+mark+")", n)
			_, get := orm.NewRepo[ubPlain](db).Get(ctx, n)
			_, eq := query.Select[ubSigned](db).Filter(query.Col[uint64]("n").Eq(n)).Count(ctx)
			_, rawPred := query.Select[ubOwner](db).Filter(query.RawPredicate("n = ?", n)).Count(ctx)
			for name, err := range map[string]error{
				"Create without a type":     orm.NewRepo[ubPlain](db).Create(ctx, &ubPlain{ID: 1, N: n}),
				"InsertMany without a type": query.NewRepo[ubPlain](db).InsertMany(ctx, []ubPlain{{ID: 1, N: n}}),
				"Create with a signed type": orm.NewRepo[ubSigned](db).Create(ctx, &ubSigned{ID: 1, N: n}),
				"raw SQL":                   raw, "a key": get, "Eq": eq, "a raw predicate": rawPred,
			} {
				if !errors.Is(err, liteorm.ErrInvalidArgument) {
					t.Errorf("%s: %v, want ErrInvalidArgument", name, err)
				}
			}
		})
	}
}

// TestGeneratedUnsignedBigInt: the model of a table declares its BIGINT UNSIGNED columns, so
// that a row it reads can be saved.
func TestGeneratedUnsignedBigInt(t *testing.T) {
	for _, b := range unsignedBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx := context.Background()
			dropTables(t, b.db, "ub_gen")
			t.Cleanup(func() { dropTables(t, b.db, "ub_gen") })
			execAll(t, b.db, "CREATE TABLE ub_gen (id BIGINT UNSIGNED PRIMARY KEY AUTO_INCREMENT, n BIGINT UNSIGNED NULL, i INT UNSIGNED NOT NULL, z BIGINT ZEROFILL NOT NULL, s BIGINT NOT NULL)")
			models, err := gen.FromDB(ctx, b.db, "ub_gen")
			if err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			if err := gen.WriteModels(&buf, "models", models...); err != nil {
				t.Fatal(err)
			}
			src := strings.Join(strings.Fields(buf.String()), " ")
			for _, want := range []string{"ID uint64 `orm:\"id,pk,type:bigint unsigned\"`", "N *uint64 `orm:\"n,type:bigint unsigned\"`", "I int64 `orm:\"i,type:int unsigned,notnull\"`", "Z uint64 `orm:\"z,type:bigint(20) unsigned zerofill,notnull\"`", "S int64 `orm:\"s,notnull\"`"} {
				if !strings.Contains(src, want) {
					t.Errorf("the model has no %s:\n%s", want, buf.String())
				}
			}
		})
	}
}

// TestUnsignedBigIntDrift: Diff reports a column with a sign where the model declares one
// without, and the statement it gives for that mends it.
func TestUnsignedBigIntDrift(t *testing.T) {
	type ubDrift struct {
		ID    int64  `orm:"id,pk,noauto"`
		N     uint64 `orm:"n,type:bigint unsigned"`
		Plain uint64 `orm:"plain"`
		Wide  int64  `orm:"wide,type:bigint"`
	}
	for _, b := range unsignedBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx, db := t.Context(), b.db
			dropTables(t, db, "ub_drift")
			t.Cleanup(func() { dropTables(t, db, "ub_drift") })
			execAll(t, db, "CREATE TABLE ub_drift (id BIGINT PRIMARY KEY, n BIGINT NOT NULL, plain BIGINT UNSIGNED NOT NULL, wide BIGINT UNSIGNED NOT NULL)")
			ch, err := orm.Diff[ubDrift](ctx, db)
			if err != nil || len(ch.Changed) != 1 || ch.Changed[0].Column != "n" {
				t.Fatalf("changed: %+v, %v; want the column n", ch.Changed, err)
			}
			up, _, err := orm.GenerateMigration[ubDrift](ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			var alter string
			for line := range strings.Lines(up) {
				if _, sql, ok := strings.Cut(line, "ALTER TABLE"); ok {
					alter = "ALTER TABLE" + strings.TrimRight(sql, ";\n")
				}
			}
			execAll(t, db, alter)
			v := ubDrift{ID: 1, N: math.MaxUint64}
			if err := orm.NewRepo[ubDrift](db).Create(ctx, &v); err != nil {
				t.Errorf("after %q: %v", alter, err)
			}
			if ch, err := orm.Diff[ubDrift](ctx, db); err != nil || !ch.Empty() {
				t.Errorf("after %q: %+v, %v", alter, ch, err)
			}
		})
	}
}
