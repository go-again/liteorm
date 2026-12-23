package ormsuite

import (
	"context"
	"reflect"
	"testing"
	"time"

	"liteorm.org/orm"
)

// Stamp stamps integer fields with the Unix time: in seconds for a bare
// autocreatetime/autoupdatetime, in milliseconds or nanoseconds for the milli
// and nano units, from an orm or a gorm tag.
type Stamp struct {
	ID         int64
	Name       string
	CreatedSec int64  `orm:"created_sec,autocreatetime"`
	CreatedMs  int64  `orm:"created_ms,autocreatetime:milli"`
	CreatedNs  int64  `gorm:"column:created_ns;autoCreateTime:nano"`
	UpdatedSec *int64 `orm:"updated_sec,autoupdatetime"`
	UpdatedMs  int64  `gorm:"column:updated_ms;autoUpdateTime:milli"`
	UpdatedNs  int64  `orm:"updated_ns,autoupdatetime:nano"`
}

func (Stamp) TableName() string { return "stamps" }

// NamedStamp has an untagged CreatedAt (an integer) and UpdatedAt (a time),
// which are stamped by name under GormNaming only.
type NamedStamp struct {
	ID        int64
	Name      string
	CreatedAt int64
	UpdatedAt *time.Time
}

func (NamedStamp) TableName() string { return "named_stamps" }

// NamedStampOptOut turns the by-name stamps off with an explicit tag.
type NamedStampOptOut struct {
	ID        int64
	Name      string
	CreatedAt *time.Time `orm:"created_at,autocreatetime:false"`
	UpdatedAt int64      `gorm:"autoUpdateTime:false"`
}

func (NamedStampOptOut) TableName() string { return "named_stamp_opt_outs" }

// migrateFresh drops each model's table and creates it again.
func migrateFresh(t *testing.T, models ...any) {
	t.Helper()
	ctx := context.Background()
	for _, m := range models {
		s, err := orm.SchemaOfType(reflect.TypeOf(m))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := DB.ExecContext(ctx, "DROP TABLE IF EXISTS "+s.Table); err != nil {
			t.Fatal(err)
		}
	}
	if err := orm.AutoMigrateAll(ctx, DB, models); err != nil {
		t.Fatal(err)
	}
}

// inWindow reports whether v, a Unix time in the unit per second, lies within
// [from, to], widened to whole units.
func inWindow(v int64, from, to time.Time, perSecond int64) bool {
	unit := time.Second / time.Duration(perSecond)
	return v >= from.Truncate(unit).UnixNano()/int64(unit) && v <= to.UnixNano()/int64(unit)
}

func TestIntegerAutoTimeUnits(t *testing.T) {
	useDB(t)
	ctx := context.Background()
	migrateFresh(t, Stamp{})
	repo := orm.NewRepo[Stamp](DB)

	from := time.Now()
	s := &Stamp{Name: "units"}
	if err := repo.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	to := time.Now()
	got, err := repo.Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	check := func(stage, field string, v int64, perSecond int64, from, to time.Time) {
		t.Helper()
		if !inWindow(v, from, to, perSecond) {
			t.Errorf("%s: %s = %d, want the Unix time between %v and %v in 1/%ds", stage, field, v, from, to, perSecond)
		}
	}
	if got.UpdatedSec == nil {
		t.Fatal("create: UpdatedSec is nil, want the Unix time in seconds")
	}
	check("create", "CreatedSec", got.CreatedSec, 1, from, to)
	check("create", "CreatedMs", got.CreatedMs, 1e3, from, to)
	check("create", "CreatedNs", got.CreatedNs, 1e9, from, to)
	check("create", "UpdatedSec", *got.UpdatedSec, 1, from, to)
	check("create", "UpdatedMs", got.UpdatedMs, 1e3, from, to)
	check("create", "UpdatedNs", got.UpdatedNs, 1e9, from, to)

	time.Sleep(5 * time.Millisecond)
	from = time.Now()
	s.Name = "units, updated"
	if err := repo.Update(ctx, s); err != nil {
		t.Fatal(err)
	}
	to = time.Now()
	upd, err := repo.Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if upd.CreatedSec != got.CreatedSec || upd.CreatedMs != got.CreatedMs || upd.CreatedNs != got.CreatedNs {
		t.Errorf("update changed the create stamps: %+v, want %+v", upd, got)
	}
	check("update", "UpdatedSec", *upd.UpdatedSec, 1, from, to)
	check("update", "UpdatedMs", upd.UpdatedMs, 1e3, from, to)
	check("update", "UpdatedNs", upd.UpdatedNs, 1e9, from, to)

	// A create stamp the caller set is kept.
	kept := &Stamp{Name: "kept", CreatedSec: 42, CreatedMs: 43, CreatedNs: 44}
	if err := repo.Create(ctx, kept); err != nil {
		t.Fatal(err)
	}
	if got, err := repo.Get(ctx, kept.ID); err != nil || got.CreatedSec != 42 || got.CreatedMs != 43 || got.CreatedNs != 44 {
		t.Errorf("caller-set create stamps = %+v, %v; want 42/43/44", got, err)
	}
}

func TestAutoTimeByNameUnderGormNaming(t *testing.T) {
	useDB(t)
	ctx := context.Background()
	orm.UseNamingStrategy(orm.GormNaming)
	t.Cleanup(func() { orm.UseNamingStrategy(orm.NativeNaming) })
	migrateFresh(t, NamedStamp{}, NamedStampOptOut{})

	from := time.Now()
	n := &NamedStamp{Name: "by name"}
	if err := orm.NewRepo[NamedStamp](DB).Create(ctx, n); err != nil {
		t.Fatal(err)
	}
	to := time.Now()
	got, err := orm.NewRepo[NamedStamp](DB).Get(ctx, n.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !inWindow(got.CreatedAt, from, to, 1) {
		t.Errorf("CreatedAt = %d, want the Unix time in seconds between %v and %v", got.CreatedAt, from, to)
	}
	if got.UpdatedAt == nil || got.UpdatedAt.Before(from.Add(-time.Second)) || got.UpdatedAt.After(to.Add(time.Second)) {
		t.Errorf("UpdatedAt = %v, want a time between %v and %v", got.UpdatedAt, from, to)
	}

	o := &NamedStampOptOut{Name: "opted out"}
	if err := orm.NewRepo[NamedStampOptOut](DB).Create(ctx, o); err != nil {
		t.Fatal(err)
	}
	if got, err := orm.NewRepo[NamedStampOptOut](DB).Get(ctx, o.ID); err != nil || got.CreatedAt != nil || got.UpdatedAt != 0 {
		t.Errorf("opted-out stamps = %+v, %v; want none", got, err)
	}
}

func TestAutoTimeNotByNameUnderNativeNaming(t *testing.T) {
	useDB(t)
	ctx := context.Background()
	migrateFresh(t, NamedStamp{})
	n := &NamedStamp{Name: "native"}
	if err := orm.NewRepo[NamedStamp](DB).Create(ctx, n); err != nil {
		t.Fatal(err)
	}
	if got, err := orm.NewRepo[NamedStamp](DB).Get(ctx, n.ID); err != nil || got.CreatedAt != 0 || got.UpdatedAt != nil {
		t.Errorf("untagged stamps under NativeNaming = %+v, %v; want none", got, err)
	}
}

// GormFlagStamp turns its stamps on and off with values GORM reads as a flag:
// any value but an empty one and false sets it, so 0, off and no stamp.
type GormFlagStamp struct {
	ID        int64
	Name      string
	Made      *time.Time `gorm:"autoCreateTime:0"`
	MadeSec   int64      `gorm:"autoCreateTime:off"`
	Touched   *time.Time `gorm:"autoUpdateTime:no"`
	Unstamped *time.Time `gorm:"autoCreateTime:"`
	Off       *time.Time `gorm:"autoCreateTime:false"`
}

func (GormFlagStamp) TableName() string { return "gorm_flag_stamps" }

func TestGormAutoTimeFlagValues(t *testing.T) {
	useDB(t)
	ctx := context.Background()
	migrateFresh(t, GormFlagStamp{})
	repo := orm.NewRepo[GormFlagStamp](DB)

	from := time.Now()
	s := &GormFlagStamp{Name: "flags"}
	if err := repo.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	to := time.Now()
	got, err := repo.Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	inRange := func(v *time.Time) bool {
		return v != nil && !v.Before(from.Add(-time.Second)) && !v.After(to.Add(time.Second))
	}
	if !inRange(got.Made) {
		t.Errorf("autoCreateTime:0: Made = %v, want a time between %v and %v", got.Made, from, to)
	}
	if !inWindow(got.MadeSec, from, to, 1) {
		t.Errorf("autoCreateTime:off: MadeSec = %d, want the Unix time in seconds between %v and %v", got.MadeSec, from, to)
	}
	if !inRange(got.Touched) {
		t.Errorf("autoUpdateTime:no: Touched = %v, want a time between %v and %v", got.Touched, from, to)
	}
	if got.Unstamped != nil || got.Off != nil {
		t.Errorf("autoCreateTime: and autoCreateTime:false stamped %v and %v, want neither", got.Unstamped, got.Off)
	}
}
