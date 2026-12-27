package conformance_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// anUser has plain fields on columns that hold NULL.
type anUser struct {
	ID    int64     `gorm:"primaryKey"`
	Name  string    `gorm:"size:40;uniqueIndex"`
	Email string    `gorm:"size:60;uniqueIndex;default:null"`
	Phone string    `gorm:"size:20"`
	Seen  time.Time `orm:"seen"`
	Plan  string    `gorm:"size:20;not null"`
}

func (anUser) TableName() string { return "an_users" }

// TestAssignNullToPlainField: a handle that reads NULL as zero writes it too, with ToNull
// and To, in an update, in a transaction and on the conflict of an upsert of either
// front-end. Without that setting default:null allows it.
func TestAssignNullToPlainField(t *testing.T) {
	ctx := context.Background()
	email, phone, seen, plan := query.Col[string]("email"), query.Col[string]("phone"), query.Col[time.Time]("seen"), query.Col[string]("plan")
	file := filepath.Join(t.TempDir(), "an.db")
	zero, plain := liveBackendsWith(t, file, liteorm.WithNullAsZero(true)), liveBackendsWith(t, file)
	for i, b := range zero {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			dropTables(t, db, "an_users")
			t.Cleanup(func() { dropTables(t, db, "an_users") })
			if err := orm.AutoMigrate[anUser](ctx, db); err != nil {
				t.Fatal(err)
			}
			users := orm.NewRepo[anUser](db)
			nulls := func(want int64, what string) {
				t.Helper()
				p := query.And(email.IsNull(), phone.IsNull(), seen.IsNull())
				if n, err := users.Filter(p).Count(ctx); err != nil || n != want {
					t.Errorf("%s: %d users with NULLs, %v; want %d", what, n, err, want)
				}
			}
			now := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
			var made []*anUser
			for _, name := range []string{"ann", "bob", "cat", "dan"} {
				u := &anUser{Name: name, Email: name + "@x", Phone: "1", Seen: now, Plan: "free"}
				if err := users.Create(ctx, u); err != nil {
					t.Fatal(err)
				}
				made = append(made, u)
			}
			toNull := []query.Assignment{email.ToNull(), query.Col[*string]("phone").To(nil), seen.ToNull()}

			if _, err := query.Update[anUser](db).Set(toNull...).Filter(query.Col[int64]("id").Eq(made[0].ID)).Exec(ctx); err != nil {
				t.Fatal(err)
			}
			nulls(1, "update")
			if err := liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
				_, err := query.Update[anUser](tx).Set(toNull...).Filter(query.Col[int64]("id").Eq(made[1].ID)).Exec(ctx)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			nulls(2, "transaction")
			again := func(u *anUser) *anUser {
				return &anUser{Name: u.Name, Email: "new@x", Phone: "2", Seen: now, Plan: "free"}
			}
			if err := users.Upsert(ctx, again(made[2]), query.OnConflict("name").Set(toNull...)); err != nil {
				t.Fatal(err)
			}
			nulls(3, "orm upsert")
			if err := query.NewRepo[anUser](db).Upsert(ctx, again(made[3]), query.OnConflict("name").Set(toNull...)); err != nil {
				t.Fatal(err)
			}
			nulls(4, "query upsert")
			got, err := users.Get(ctx, made[0].ID)
			if err != nil || got.Email != "" || got.Phone != "" || !got.Seen.IsZero() || got.Name != "ann" {
				t.Errorf("read back: %+v, %v", got, err)
			}

			// A full update writes the zero values that the read made of the NULLs.
			if err := users.Update(ctx, &got); err != nil {
				t.Fatal(err)
			}
			if n, err := users.Filter(email.Eq("")).Count(ctx); err != nil || n != 1 {
				t.Errorf("after a full update %d users have the email '', %v; want 1", n, err)
			}
			bob, err := users.Get(ctx, made[1].ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := users.Update(ctx, &bob); !errors.Is(err, liteorm.ErrUnique) {
				t.Errorf("a full update of a second user without an email: %v, want ErrUnique", err)
			}

			byID := query.Update[anUser](plain[i].db).Filter(query.Col[int64]("id").Eq(made[0].ID))
			if n, err := byID.Set(email.ToNull()).Exec(ctx); err != nil || n != 1 {
				t.Errorf("default:null without WithNullAsZero: %d, %v", n, err)
			}
			for _, a := range []query.Assignment{phone.ToNull(), plan.ToNull()} {
				if _, err := query.Update[anUser](plain[i].db).Set(a).Where("1 = 1").Exec(ctx); err == nil {
					t.Errorf("%+v without WithNullAsZero: no error", a)
				}
			}
			if _, err := query.Update[anUser](db).Set(plan.ToNull()).Where("1 = 1").Exec(ctx); err == nil || errors.Is(err, liteorm.ErrNotNull) {
				t.Errorf("a notnull column: %v, want an error before the statement", err)
			}
		})
	}
}

// anFile has columns of bytes that hold NULL, one of them the key of its folder.
type anFile struct {
	ID     int64             `orm:"id,pk"`
	Name   string            `orm:"name,size:40,unique"`
	Data   []byte            `orm:"data"`
	Attrs  map[string]string `orm:"attrs,codec:gob"`
	Folder []byte            `orm:"folder,size:16"`
}

type anFolder struct {
	ID    []byte   `orm:"id,pk,size:16"`
	Files []anFile `orm:"fk:folder"`
}

func (anFile) TableName() string   { return "an_files" }
func (anFolder) TableName() string { return "an_folders" }

// TestAssignNullToBytes: ToNull, and To with nil bytes, set a column of bytes to NULL in an
// update, on the conflict of an upsert and in an insert from a query, and Clear of a relation
// does so with a foreign key of bytes.
func TestAssignNullToBytes(t *testing.T) {
	ctx := t.Context()
	name, data, attrs := query.Col[string]("name"), query.Col[[]byte]("data"), query.Col[map[string]string]("attrs")
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			drop := func() { dropTables(t, b.db, "an_files", "an_folders") }
			drop()
			t.Cleanup(drop)
			if err := orm.AutoMigrateAll(ctx, b.db, []any{anFolder{}, anFile{}}); err != nil {
				t.Fatal(err)
			}
			files := query.NewRepo[anFile](b.db)
			folder := anFolder{ID: []byte{0, 1, 0xff}}
			if err := orm.NewRepo[anFolder](b.db).Create(ctx, &folder); err != nil {
				t.Fatal(err)
			}
			full := func(name string) *anFile {
				return &anFile{Name: name, Data: []byte{0, 0xfe}, Attrs: map[string]string{"a": "b"}, Folder: folder.ID}
			}
			set := map[string][]query.Assignment{
				"ToNull": {data.ToNull(), attrs.ToNull()},
				"To":     {data.To(nil), attrs.ToNull()},
			}
			for how, set := range set {
				for _, what := range []string{"update", "upsert", "insert from a query"} {
					key := how + " " + what
					var err error
					if what != "insert from a query" {
						if err := files.Insert(ctx, full(key)); err != nil {
							t.Fatal(err)
						}
					}
					switch what {
					case "update":
						_, err = query.Update[anFile](b.db).Set(set...).Filter(name.Eq(key)).Exec(ctx)
					case "upsert":
						err = files.Upsert(ctx, full(key), query.OnConflict("name").Set(set...))
					default:
						_, err = query.InsertFrom[anFile](b.db, query.Select[anFolder](b.db)).Set(name.To(key)).Set(set...).Exec(ctx)
					}
					if err != nil {
						t.Errorf("%s: %v", key, err)
						continue
					}
					if n, err := query.Select[anFile](b.db).Filter(name.Eq(key), data.IsNull(), attrs.IsNull()).Count(ctx); err != nil || n != 1 {
						t.Errorf("%s: %d rows with NULLs, %v; want 1", key, n, err)
					}
				}
			}
			held, err := orm.AssociationOf[anFolder, anFile](b.db, &folder, "Files")
			if err != nil {
				t.Fatal(err)
			}
			if err := held.Clear(ctx); err != nil {
				t.Errorf("Clear: %v", err)
			}
			if n, err := held.Count(ctx); err != nil || n != 0 {
				t.Errorf("%d files after Clear, %v", n, err)
			}
		})
	}
}
