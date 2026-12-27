package scan

import (
	"slices"
	"testing"
)

type accessModel struct {
	ID         int64
	Name       string
	Views      int    `orm:"views,readonly"`
	Secret     string `orm:"secret,writeonly"`
	Born       string `gorm:"column:born;<-:create"`
	Touched    string `gorm:"column:touched;<-:update"`
	Computed   string `gorm:"column:computed;->"`
	WriteOnly  string `gorm:"column:write_only;->:false;<-"`
	NoAccess   string `gorm:"column:no_access;->:false"`
	NoWrite    string `gorm:"column:no_write;<-:false"`
	CreateOnly string `orm:"create_only,<-:create"`
}

// TestColumnSetsFollowFieldAccess: the read, create and update column lists
// follow each field's permissions; Columns stays the full set.
func TestColumnSetsFollowFieldAccess(t *testing.T) {
	all := []string{"id", "name", "views", "secret", "born", "touched", "computed", "write_only", "no_access", "no_write", "create_only"}
	if got := Columns[accessModel](false); !slices.Equal(got, all) {
		t.Errorf("Columns(false) = %v, want %v", got, all)
	}
	cases := []struct {
		name string
		got  []string
		want []string
	}{
		{"ReadColumns", ReadColumns[accessModel](), []string{"id", "name", "views", "born", "touched", "computed", "no_write", "create_only"}},
		{"CreateColumns", CreateColumns[accessModel](), []string{"id", "name", "secret", "born", "write_only", "create_only"}},
		{"UpdateColumns", UpdateColumns[accessModel](), []string{"name", "secret", "touched", "write_only"}},
	}
	for _, c := range cases {
		if !slices.Equal(c.got, c.want) {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
}
