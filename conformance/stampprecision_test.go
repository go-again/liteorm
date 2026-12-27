package conformance_test

import (
	"database/sql"
	"database/sql/driver"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// spSecond is a time whose column keeps whole seconds.
type spSecond struct{ time.Time }

func (spSecond) ColumnTypes() dialect.ColumnTypes {
	return dialect.ColumnTypes{SQLite: "TIMESTAMP", Postgres: "TIMESTAMP(0) WITH TIME ZONE", MySQL: "DATETIME", SQLServer: "DATETIME2(0)"}
}
func (s spSecond) Value() (driver.Value, error) {
	if s.IsZero() {
		return nil, nil
	}
	return s.Time, nil
}
func (s *spSecond) Scan(src any) error {
	var n sql.NullTime
	err := n.Scan(src)
	s.Time = n.Time
	return err
}

// spDeleted is a deletion time whose column keeps tenths of a second.
type spDeleted sql.NullTime

func (spDeleted) ColumnTypes() dialect.ColumnTypes {
	return dialect.ColumnTypes{SQLite: "TIMESTAMP", Postgres: "TIMESTAMPTZ(1)", MySQL: "DATETIME(1)", SQLServer: "DATETIMEOFFSET(1)"}
}
func (d spDeleted) Value() (driver.Value, error) { return sql.NullTime(d).Value() }
func (d *spDeleted) Scan(src any) error          { return (*sql.NullTime)(d).Scan(src) }

// The models have one column for each stamp, declared with less precision than the clock.
type (
	spGorm struct {
		ID        int64      `gorm:"column:id;primaryKey"`
		Name      string     `gorm:"column:name"`
		CreatedAt time.Time  `gorm:"column:created_at;autoCreateTime;precision:3"`
		UpdatedAt time.Time  `gorm:"column:updated_at;autoUpdateTime;precision:3"`
		DeletedAt *time.Time `gorm:"column:deleted_at;softDelete;precision:3"`
	}
	spOwn struct {
		ID        int64     `orm:"id,pk"`
		Name      string    `orm:"name"`
		CreatedAt spSecond  `orm:"created_at,autocreatetime"`
		UpdatedAt *spSecond `orm:"updated_at,autoupdatetime"`
		DeletedAt spDeleted `orm:"deleted_at,softdelete"`
	}
	spMilli struct {
		ID        int64        `orm:"id,pk"`
		Name      string       `orm:"name"`
		CreatedAt sql.NullTime `orm:"created_at,autocreatetime,type:datetime(3)"`
		UpdatedAt time.Time    `orm:"updated_at,autoupdatetime,type:DATETIME(3)"`
		DeletedAt sql.NullTime `orm:"deleted_at,softdelete,type:datetime(3)"`
	}
	spTimestamp struct {
		ID        int64      `orm:"id,pk"`
		Name      string     `orm:"name"`
		CreatedAt time.Time  `orm:"created_at,autocreatetime,type:timestamp(1)"`
		UpdatedAt time.Time  `orm:"updated_at,autoupdatetime,type:timestamp(2)"`
		DeletedAt *time.Time `orm:"deleted_at,softdelete,type:timestamp(0) null"`
	}
	spZoned struct {
		ID        int64      `orm:"id,pk"`
		Name      string     `orm:"name"`
		CreatedAt time.Time  `orm:"created_at,autocreatetime,type:timestamptz(3)"`
		UpdatedAt time.Time  `orm:"updated_at,autoupdatetime,type:timestamp with time zone"`
		DeletedAt *time.Time `orm:"deleted_at,softdelete,type:timestamp (0) with time zone"`
	}
	spOld struct {
		ID        int64      `orm:"id,pk"`
		Name      string     `orm:"name"`
		CreatedAt time.Time  `orm:"created_at,autocreatetime,type:smalldatetime"`
		UpdatedAt time.Time  `orm:"updated_at,autoupdatetime,type:datetime"`
		DeletedAt *time.Time `orm:"deleted_at,softdelete,type:datetime"`
	}
	spOffset struct {
		ID        int64      `orm:"id,pk"`
		Name      string     `orm:"name"`
		CreatedAt time.Time  `orm:"created_at,autocreatetime,type:datetimeoffset(3)"`
		UpdatedAt time.Time  `orm:"updated_at,autoupdatetime,type:datetime2"`
		DeletedAt *time.Time `orm:"deleted_at,softdelete,type:datetimeoffset"`
	}
	// spLocal keeps its times in another zone.
	spLocal struct {
		ID        int64      `orm:"id,pk"`
		Name      string     `orm:"name"`
		CreatedAt time.Time  `orm:"created_at,autocreatetime,type:datetime,tz:Asia/Kolkata"`
		UpdatedAt time.Time  `orm:"updated_at,autoupdatetime,type:datetime,tz:Asia/Kolkata"`
		DeletedAt *time.Time `orm:"deleted_at,softdelete,type:datetime,tz:Asia/Kolkata"`
	}
)

func (spGorm) TableName() string      { return "sp_rows0" }
func (spOwn) TableName() string       { return "sp_rows1" }
func (spMilli) TableName() string     { return "sp_rows2" }
func (spTimestamp) TableName() string { return "sp_rows3" }
func (spZoned) TableName() string     { return "sp_rows4" }
func (spOld) TableName() string       { return "sp_rows5" }
func (spOffset) TableName() string    { return "sp_rows6" }
func (spLocal) TableName() string     { return "sp_rows7" }

// spStamps is a created, an updated and a deleted time; the zero one is NULL.
type spStamps [3]time.Time

func spDeref(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

func (r *spGorm) row() (*int64, *string, spStamps) {
	return &r.ID, &r.Name, spStamps{r.CreatedAt, r.UpdatedAt, spDeref(r.DeletedAt)}
}
func (r *spOwn) row() (*int64, *string, spStamps) {
	s := spStamps{r.CreatedAt.Time, {}, r.DeletedAt.Time}
	if r.UpdatedAt != nil {
		s[1] = r.UpdatedAt.Time
	}
	return &r.ID, &r.Name, s
}
func (r *spMilli) row() (*int64, *string, spStamps) {
	return &r.ID, &r.Name, spStamps{r.CreatedAt.Time, r.UpdatedAt, r.DeletedAt.Time}
}
func (r *spTimestamp) row() (*int64, *string, spStamps) {
	return &r.ID, &r.Name, spStamps{r.CreatedAt, r.UpdatedAt, spDeref(r.DeletedAt)}
}
func (r *spZoned) row() (*int64, *string, spStamps) {
	return &r.ID, &r.Name, spStamps{r.CreatedAt, r.UpdatedAt, spDeref(r.DeletedAt)}
}
func (r *spOld) row() (*int64, *string, spStamps) {
	return &r.ID, &r.Name, spStamps{r.CreatedAt, r.UpdatedAt, spDeref(r.DeletedAt)}
}
func (r *spOffset) row() (*int64, *string, spStamps) {
	return &r.ID, &r.Name, spStamps{r.CreatedAt, r.UpdatedAt, spDeref(r.DeletedAt)}
}
func (r *spLocal) row() (*int64, *string, spStamps) {
	return &r.ID, &r.Name, spStamps{r.CreatedAt, r.UpdatedAt, spDeref(r.DeletedAt)}
}

type spModel[T any] interface {
	*T
	row() (id *int64, name *string, at spStamps)
}

// spCheck writes rows of the model T in every way that stamps them, and compares the times
// in the struct with those in the row, by reading it and by a filter on each time.
func spCheck[T any, P spModel[T]](t *testing.T, b liveDB) {
	t.Helper()
	ctx := t.Context()
	table := any(*new(T)).(interface{ TableName() string }).TableName()
	dropTables(t, b.db, table)
	t.Cleanup(func() { dropTables(t, b.db, table) })
	// Each reading is later than the last, with digits no column here keeps.
	at := time.Date(2031, 2, 3, 4, 5, 59, 987_654_321, time.UTC)
	db := liteorm.New(b.db.Querier(), b.db.Dialect(), liteorm.WithClock(func() time.Time {
		at = at.Add(7*time.Minute + 111*time.Millisecond)
		return at
	}))
	if err := orm.AutoMigrate[T](ctx, db); err != nil {
		t.Fatal(err)
	}
	repo := orm.NewRepo[T](db)
	check := func(step string, v *T) {
		t.Helper()
		id, _, want := P(v).row()
		got, err := repo.IncludeDeleted().Get(ctx, *id)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		_, _, stored := P(&got).row()
		for i, col := range []string{"created_at", "updated_at", "deleted_at"} {
			if !want[i].Equal(stored[i]) {
				t.Errorf("%s: %s is %s in the struct and %s in the row", step, col, want[i].UTC().Format(time.RFC3339Nano), stored[i].UTC().Format(time.RFC3339Nano))
			}
			if want[i].IsZero() {
				continue
			}
			if b.id == conformance.BackendSQLite && want[i].Nanosecond()%1000 != 321 {
				t.Errorf("%s: %s is %s, without the digits SQLite keeps", step, col, want[i])
			}
			if late := at.Sub(want[i]); late < -time.Millisecond || late > time.Minute && i == 1 {
				t.Errorf("%s: %s is %s before the time of the clock", step, col, late)
			}
			if n, err := query.Select[T](db).Filter(query.Col[time.Time](col).Eq(want[i]), query.Col[int64]("id").Eq(*id)).Count(ctx); err != nil || n != 1 {
				t.Errorf("%s: a filter on %s finds %d rows, %v", step, col, n, err)
			}
		}
	}
	step := func(name string, v *T, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		check(name, v)
	}
	v := new(T)
	step("Create", v, repo.Create(ctx, v))
	step("Update", v, repo.Update(ctx, v))
	step("Save", v, repo.Save(ctx, v))
	step("UpdateOnly", v, repo.UpdateOnly(ctx, v, "name", "updated_at"))
	step("Delete", v, repo.Delete(ctx, v))
	step("Restore", v, repo.Restore(ctx, v))
	many := []*T{new(T), new(T)}
	if err := repo.CreateMany(ctx, many, 10); err != nil {
		t.Fatal(err)
	}
	ids, err := query.Pluck(ctx, query.Select[T](db).OrderBy(query.Asc(query.Col[int64]("id"))), query.Col[int64]("id"))
	if err != nil || len(ids) != 3 {
		t.Fatalf("%d rows, %v", len(ids), err)
	}
	for i, m := range many { // MySQL doesn't return the keys of a batch
		id, _, _ := P(m).row()
		*id = ids[i+1]
		check("CreateMany", m)
	}
	if _, err := repo.Where("id = ?", ids[1]).DeleteMatching(ctx); err != nil {
		t.Fatal(err)
	}
	row, err := repo.OnlyDeleted().Get(ctx, ids[1])
	if err != nil {
		t.Fatal(err)
	}
	check("DeleteMatching", &row)
}

// TestSetTimeKeepsItsDigits: a time the caller sets is no stamp, and is left as it is.
func TestSetTimeKeepsItsDigits(t *testing.T) {
	own := time.Date(2030, 1, 2, 3, 4, 5, 123_456_789, time.UTC)
	for _, b := range liveBackends(t) {
		dropTables(t, b.db, "sp_rows0")
		t.Cleanup(func() { dropTables(t, b.db, "sp_rows0") })
		if err := orm.AutoMigrate[spGorm](t.Context(), b.db); err != nil {
			t.Fatal(err)
		}
		v := spGorm{CreatedAt: own, UpdatedAt: own}
		if err := orm.NewRepo[spGorm](b.db).Create(t.Context(), &v); err != nil || v.CreatedAt != own || v.UpdatedAt != own {
			t.Errorf("%s: created %v and updated %v, %v; want both as they were set", b.id, v.CreatedAt, v.UpdatedAt, err)
		}
	}
}

// TestStampPrecision: a stamp is a time that its column holds, where the field declares the
// column's precision, so that the struct says what the row does.
func TestStampPrecision(t *testing.T) {
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			t.Run("precision in a gorm tag", func(t *testing.T) { spCheck[spGorm](t, b) })
			t.Run("a type of its own", func(t *testing.T) { spCheck[spOwn](t, b) })
			switch b.id {
			case conformance.BackendSQLite:
				t.Run("datetime(3)", func(t *testing.T) { spCheck[spMilli](t, b) })
				t.Run("timestamp", func(t *testing.T) { spCheck[spTimestamp](t, b) })
			case conformance.BackendPostgres:
				t.Run("timestamp", func(t *testing.T) { spCheck[spTimestamp](t, b) })
				t.Run("with time zone", func(t *testing.T) { spCheck[spZoned](t, b) })
			case conformance.BackendMSSQL:
				t.Run("datetime", func(t *testing.T) { spCheck[spOld](t, b) })
				t.Run("datetimeoffset", func(t *testing.T) { spCheck[spOffset](t, b) })
				t.Run("datetime of a zone", func(t *testing.T) { spCheck[spLocal](t, b) })
			default:
				t.Run("datetime(3)", func(t *testing.T) { spCheck[spMilli](t, b) })
				t.Run("timestamp", func(t *testing.T) { spCheck[spTimestamp](t, b) })
				t.Run("datetime of a zone", func(t *testing.T) { spCheck[spLocal](t, b) })
			}
		})
	}
}
