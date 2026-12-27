package orm

import (
	"context"
	"strings"
	"testing"
)

type gvPoint struct{ X, Y int }

// GormValue has gorm's name; its result type doesn't matter.
func (*gvPoint) GormValue(context.Context) string { return "" }

type gvPlace struct {
	ID int64
	At gvPoint
}

// TestGormValueType: the error for a field whose type writes itself as SQL in gorm says so.
func TestGormValueType(t *testing.T) {
	_, err := SchemaOf[gvPlace]()
	if err == nil || !strings.HasPrefix(err.Error(), "orm: gvPlace.At (gvPoint): no foreign key found") || !strings.Contains(err.Error(), "gvPoint has a GormValue method") {
		t.Errorf("err = %v, want one that names GormValue", err)
	}
}
