package conformance_test

import (
	"testing"

	"liteorm.org/orm"
)

type diFlag struct {
	ID    int64
	On    bool
	Count int64
	Price float64
}

func (diFlag) TableName() string { return "di_flags" }

// TestNumericFlagIsNoChange: the NUMERIC column that gorm gives a boolean on SQLite is the
// model's, and one of another kind isn't.
func TestNumericFlagIsNoChange(t *testing.T) {
	db := liveBackends(t)[0].db
	execAll(t, db, "CREATE TABLE di_flags (id INTEGER PRIMARY KEY AUTOINCREMENT, `on` numeric, count NUMERIC, price numeric)")
	ch, err := orm.Diff[diFlag](t.Context(), db)
	if err != nil || len(ch.Changed) != 1 || ch.Changed[0].Column != "price" {
		t.Errorf("Diff = %+v, %v; want a change of price alone", ch.Changed, err)
	}
	execAll(t, db, "DROP TABLE di_flags", "CREATE TABLE di_flags (id NUMERIC PRIMARY KEY, `on` INTEGER, count INTEGER, price REAL)")
	if ch, err = orm.Diff[diFlag](t.Context(), db); err != nil || len(ch.Changed) != 1 || ch.Changed[0].Column != "id" {
		t.Errorf("Diff = %+v, %v; want a change of the key", ch.Changed, err)
	}
}
