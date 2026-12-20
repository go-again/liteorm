package orm

import (
	"context"
	"database/sql"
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
