package orm

import (
	"database/sql"
	"reflect"
	"testing"

	"liteorm.org/internal/scan"
)

type ucSoft struct {
	ID        int64
	Email     string `orm:"email,unique"`
	Tenant    int64  `orm:"tenant,uniqueindex:uc_soft_pair"`
	Code      string `orm:"code,uniqueindex:uc_soft_pair"`
	Name      string
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

type ucAll struct {
	ID        int64
	Email     string       `orm:"email,uniqueindex::includedeleted"`
	Tenant    int64        `orm:"tenant,uniqueindex:uc_all_pair,uniqueindex:uc_all_live"`
	Code      string       `orm:"code,uniqueindex:uc_all_pair:includedeleted,uniqueindex:uc_all_live"`
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

type ucHard struct {
	ID    int64
	Email string `orm:"email,unique"`
}

// The conflict columns of an upsert match a live-rows-only unique index when
// they are exactly its columns, in any order and letter case, unless a unique index of
// every row has them too.
func TestLiveRowsConflictColumn(t *testing.T) {
	soft, err := SchemaOf[ucSoft]()
	if err != nil {
		t.Fatal(err)
	}
	hard, err := SchemaOf[ucHard]()
	if err != nil {
		t.Fatal(err)
	}
	all, err := SchemaOf[ucAll]()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		s    *Schema
		cols []string
		want string
	}{
		{soft, []string{"email"}, "deleted_at"},
		{soft, []string{"EMAIL"}, "deleted_at"},
		{soft, []string{"code", "tenant"}, "deleted_at"},
		{soft, []string{"tenant"}, ""},
		{soft, []string{"tenant", "code", "name"}, ""},
		{soft, []string{"name"}, ""},
		{soft, []string{"id"}, ""},
		{soft, nil, ""},
		{hard, []string{"email"}, ""},
		{all, []string{"email"}, ""},
		{all, []string{"tenant", "code"}, ""},
	} {
		if got := liveRowsConflictColumn(c.s, c.cols); got != c.want {
			t.Errorf("%s %v: %q, want %q", c.s.Table, c.cols, got, c.want)
		}
	}
	if got := scan.LiveRowsConflictColumn(reflect.TypeFor[ucSoft](), []string{"email"}); got != "deleted_at" {
		t.Errorf("the installed resolver: %q, want deleted_at", got)
	}
	if got := scan.LiveRowsConflictColumn(reflect.TypeFor[int](), []string{"email"}); got != "" {
		t.Errorf("the installed resolver on a non-model: %q, want none", got)
	}
}
