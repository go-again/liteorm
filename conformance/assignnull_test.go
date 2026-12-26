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
			if err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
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
