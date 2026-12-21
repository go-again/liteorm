package scan

import (
	"reflect"
	"slices"
	"testing"
)

type readColsModel struct {
	ID     int64
	Name   string
	Secret string `orm:"secret,writeonly"`
	Shown  string `gorm:"column:shown;<-:false"`
	Hidden string `gorm:"column:hidden;->:false"`
}

// ReadColumnsOf lists the same columns as ReadColumns for the same type.
func TestReadColumnsOfMatchesReadColumns(t *testing.T) {
	got := ReadColumnsOf(reflect.TypeFor[readColsModel]())
	if want := ReadColumns[readColsModel](); !slices.Equal(got, want) {
		t.Fatalf("ReadColumnsOf = %v, ReadColumns = %v", got, want)
	}
	if want := []string{"id", "name", "shown"}; !slices.Equal(got, want) {
		t.Fatalf("ReadColumnsOf = %v, want %v", got, want)
	}
}
