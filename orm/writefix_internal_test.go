package orm

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"liteorm.org/internal/sqlgen"
)

type sdNullGenericRow struct {
	ID        int64
	DeletedAt sql.Null[time.Time] `orm:"deleted_at,soft_delete"`
}

func (sdNullGenericRow) TableName() string { return "sd_null_generic_rows" }

// wrSoftHooked records the soft-delete field its AfterDelete hook sees.
type wrSoftHooked struct {
	ID        int64
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (wrSoftHooked) TableName() string { return "wr_soft_hookeds" }

var wrSoftHookedSeen sql.NullTime

func (v *wrSoftHooked) AfterDelete(context.Context, *Event[wrSoftHooked]) error {
	wrSoftHookedSeen = v.DeletedAt
	return nil
}

// softDeleteArg returns the deletion time bound to the soft Delete recorded in
// rec, the first argument of its only statement.
func softDeleteArg(t *testing.T, rec *recordSession) time.Time {
	t.Helper()
	if len(rec.stmts) != 1 || len(rec.args[0]) == 0 {
		t.Fatalf("statements = %q, want one UPDATE", rec.stmts)
	}
	at, ok := rec.args[0][0].(time.Time)
	if !ok || at.IsZero() {
		t.Fatalf("deletion time argument = %v, want a time", rec.args[0][0])
	}
	return at
}

// A soft Delete sets the model's soft-delete field to the deletion time it
// wrote, for every accepted field type, before the After hook runs.
func TestSoftDeleteStampsTheModel(t *testing.T) {
	ctx := context.Background()
	t.Run("*time.Time", func(t *testing.T) {
		rec := &recordSession{d: sqlgen.SQLite}
		v := &wrSoft{ID: 1}
		if err := NewRepo[wrSoft](rec).Delete(ctx, v); err != nil {
			t.Fatal(err)
		}
		if at := softDeleteArg(t, rec); v.DeletedAt == nil || !v.DeletedAt.Equal(at) {
			t.Errorf("DeletedAt = %v, want %v", v.DeletedAt, at)
		}
	})
	t.Run("sql.NullTime", func(t *testing.T) {
		wrSoftHookedSeen = sql.NullTime{}
		rec := &recordSession{d: sqlgen.SQLite}
		v := &wrSoftHooked{ID: 1}
		if err := NewRepo[wrSoftHooked](rec).Delete(ctx, v); err != nil {
			t.Fatal(err)
		}
		at := softDeleteArg(t, rec)
		if !v.DeletedAt.Valid || !v.DeletedAt.Time.Equal(at) {
			t.Errorf("DeletedAt = %v, want %v", v.DeletedAt, at)
		}
		if wrSoftHookedSeen != v.DeletedAt {
			t.Errorf("AfterDelete saw %v, want %v", wrSoftHookedSeen, v.DeletedAt)
		}
	})
	t.Run("sql.Null[time.Time]", func(t *testing.T) {
		rec := &recordSession{d: sqlgen.SQLite}
		v := &sdNullGenericRow{ID: 1}
		if err := NewRepo[sdNullGenericRow](rec).Delete(ctx, v); err != nil {
			t.Fatal(err)
		}
		if at := softDeleteArg(t, rec); !v.DeletedAt.Valid || !v.DeletedAt.V.Equal(at) {
			t.Errorf("DeletedAt = %v, want %v", v.DeletedAt, at)
		}
	})
	t.Run("ForceDelete leaves it", func(t *testing.T) {
		rec := &recordSession{d: sqlgen.SQLite}
		v := &wrSoft{ID: 1}
		if err := NewRepo[wrSoft](rec).ForceDelete(ctx, v); err != nil {
			t.Fatal(err)
		}
		if v.DeletedAt != nil {
			t.Errorf("DeletedAt = %v after a hard delete, want nil", v.DeletedAt)
		}
	})
}

type stampNullGeneric struct {
	ID        int64
	CreatedAt sql.Null[time.Time] `orm:"created_at,autocreatetime"`
	UpdatedAt sql.Null[time.Time] `orm:"updated_at,autoupdatetime"`
}

func (stampNullGeneric) TableName() string { return "stamp_null_generics" }

// Auto timestamps stamp a sql.Null[time.Time] field like the other nullable
// time types, and an autocreatetime one only while it is unset.
func TestAutoTimesStampNullGeneric(t *testing.T) {
	ctx := context.Background()
	rec := &recordSession{d: sqlgen.SQLite}
	v := &stampNullGeneric{}
	if err := NewRepo[stampNullGeneric](rec).Create(ctx, v); err != nil {
		t.Fatal(err)
	}
	if !v.CreatedAt.Valid || !v.UpdatedAt.Valid {
		t.Fatalf("after Create: CreatedAt = %v, UpdatedAt = %v, want both set", v.CreatedAt, v.UpdatedAt)
	}
	created := v.CreatedAt
	v.ID = 1
	if err := NewRepo[stampNullGeneric](rec).Update(ctx, v); err != nil {
		t.Fatal(err)
	}
	if v.CreatedAt != created {
		t.Errorf("Update changed CreatedAt to %v", v.CreatedAt)
	}
}

type asOwner struct {
	ID    int64
	Items []asItem
	Tags  []asTag `orm:"m2m:as_owner_tags"`
}

func (asOwner) TableName() string { return "as_owners" }

type asItem struct {
	ID        int64
	AsOwnerID *int64
}

func (asItem) TableName() string { return "as_items" }

type asTag struct {
	ID   int64
	Name string
}

func (asTag) TableName() string { return "as_tags" }

// Linking a target whose key is zero (never created) is an error naming the
// association and the target's position, and runs nothing, even when other
// targets in the call are valid.
func TestAssociationLinkRejectsZeroKeyTarget(t *testing.T) {
	ctx := context.Background()
	owner := &asOwner{ID: 1}
	cases := map[string]struct {
		run  func(*recordSession) error
		want string
	}{
		"has-many Append": {
			run: func(rec *recordSession) error {
				a, err := Assoc[asOwner, asItem](rec, "Items", owner)
				if err != nil {
					return err
				}
				return a.Append(ctx, &asItem{ID: 5}, &asItem{})
			},
			want: "orm: Append on asOwner.Items: target 1 has a zero key",
		},
		"has-many Replace": {
			run: func(rec *recordSession) error {
				a, err := Assoc[asOwner, asItem](rec, "Items", owner)
				if err != nil {
					return err
				}
				return a.Replace(ctx, &asItem{})
			},
			want: "orm: Replace on asOwner.Items: target 0 has a zero key",
		},
		"many-to-many Append": {
			run: func(rec *recordSession) error {
				a, err := Assoc[asOwner, asTag](rec, "Tags", owner)
				if err != nil {
					return err
				}
				return a.Append(ctx, &asTag{ID: 5}, &asTag{})
			},
			want: "orm: Append on asOwner.Tags: target 1 has a zero key",
		},
		"Attach": {
			run: func(rec *recordSession) error {
				return Attach[asOwner, asTag](ctx, rec, "Tags", owner, &asTag{ID: 5}, &asTag{})
			},
			want: "orm: Attach on asOwner.Tags: target 1 has a zero key",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			rec := &recordSession{d: sqlgen.SQLite}
			err := c.run(rec)
			if err == nil || !strings.HasPrefix(err.Error(), c.want) {
				t.Errorf("err = %v, want it to start with %q", err, c.want)
			}
			if len(rec.stmts) != 0 {
				t.Errorf("statements ran: %q", rec.stmts)
			}
		})
	}
}

// Linking to an owner that was never created, or to a nil owner, is an error
// that runs nothing: it would take the targets away from the owner they have.
func TestAssociationLinkRejectsZeroKeyOwner(t *testing.T) {
	ctx := context.Background()
	link := map[string]func(*recordSession, *asOwner) error{
		"Append on asOwner.Items": func(rec *recordSession, o *asOwner) error {
			a, err := Assoc[asOwner, asItem](rec, "Items", o)
			if err != nil {
				return err
			}
			return a.Append(ctx, &asItem{ID: 5})
		},
		"Replace on asOwner.Items": func(rec *recordSession, o *asOwner) error {
			a, err := Assoc[asOwner, asItem](rec, "Items", o)
			if err != nil {
				return err
			}
			return a.Replace(ctx, &asItem{ID: 5})
		},
		"Append on asOwner.Tags": func(rec *recordSession, o *asOwner) error {
			a, err := Assoc[asOwner, asTag](rec, "Tags", o)
			if err != nil {
				return err
			}
			return a.Append(ctx, &asTag{ID: 5})
		},
		"Replace on asOwner.Tags": func(rec *recordSession, o *asOwner) error {
			a, err := Assoc[asOwner, asTag](rec, "Tags", o)
			if err != nil {
				return err
			}
			return a.Replace(ctx, &asTag{ID: 5})
		},
		"Attach on asOwner.Tags": func(rec *recordSession, o *asOwner) error {
			return Attach[asOwner, asTag](ctx, rec, "Tags", o, &asTag{ID: 5})
		},
	}
	for name, run := range link {
		for want, owner := range map[string]*asOwner{
			`the owner has a zero key "id"`:   {},
			"the owner is a nil *orm.asOwner": nil,
		} {
			t.Run(name+"/"+want, func(t *testing.T) {
				rec := &recordSession{d: sqlgen.SQLite}
				err := run(rec, owner)
				if err == nil || !strings.HasPrefix(err.Error(), "orm: "+name+": "+want) {
					t.Errorf("err = %v, want it to start with %q", err, "orm: "+name+": "+want)
				}
				if len(rec.stmts) != 0 {
					t.Errorf("statements ran: %q", rec.stmts)
				}
			})
		}
	}
}
