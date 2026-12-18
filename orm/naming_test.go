package orm_test

import (
	"testing"

	"liteorm.org/orm"
)

type plUser struct{ ID int64 }
type plCategory struct{ ID int64 }
type plBox struct{ ID int64 }
type plUserProfile struct{ ID int64 }
type plPerson struct{ ID int64 }
type plQuiz struct{ ID int64 }

type plExplicit struct{ ID int64 }

func (plExplicit) TableName() string { return "my_explicit" }

func tableOf[T any](t *testing.T) string {
	t.Helper()
	s, err := orm.SchemaOf[T]()
	if err != nil {
		t.Fatal(err)
	}
	return s.Table
}

func TestUsePluralTableNames(t *testing.T) {
	// Default (off): exact snake_case singular.
	if got := tableOf[plUser](t); got != "pl_user" {
		t.Fatalf("default table name = %q, want pl_user", got)
	}

	orm.UsePluralTableNames(true)
	t.Cleanup(func() { orm.UsePluralTableNames(false) })
	// The default z->es rule gives the wrong plural for "quiz"; register the real
	// one. (Keyed on the bare last segment, so it applies to the pl_quiz table.)
	orm.RegisterPlural("quiz", "quizzes")

	for _, tc := range []struct{ got, want string }{
		{tableOf[plUser](t), "pl_users"},
		{tableOf[plCategory](t), "pl_categories"},
		{tableOf[plBox](t), "pl_boxes"},
		{tableOf[plUserProfile](t), "pl_user_profiles"},
		{tableOf[plPerson](t), "pl_people"},     // built-in irregular (person -> people)
		{tableOf[plQuiz](t), "pl_quizzes"},      // RegisterPlural override of the rule
		{tableOf[plExplicit](t), "my_explicit"}, // explicit TableName always wins
	} {
		if tc.got != tc.want {
			t.Errorf("table name = %q, want %q", tc.got, tc.want)
		}
	}

	// Toggling back restores the singular default (the cache was reset).
	orm.UsePluralTableNames(false)
	if got := tableOf[plUser](t); got != "pl_user" {
		t.Errorf("after toggle off, table name = %q, want pl_user", got)
	}
}

type HAProxyHTTPSRule struct{ ID int64 }
type Person struct{ ID int64 }
type ChatMsg struct{ ID int64 }

func TestGormNamingTableNames(t *testing.T) {
	orm.UseNamingStrategy(orm.GormNaming)
	t.Cleanup(func() { orm.UseNamingStrategy(orm.NativeNaming) })
	for _, tc := range []struct{ got, want string }{
		{tableOf[HAProxyHTTPSRule](t), "ha_proxy_http_s_rules"},
		{tableOf[Person](t), "people"},
		{tableOf[ChatMsg](t), "chat_msgs"},
		{tableOf[plExplicit](t), "my_explicit"}, // explicit TableName always wins
	} {
		if tc.got != tc.want {
			t.Errorf("GormNaming table name = %q, want %q", tc.got, tc.want)
		}
	}
	// UsePluralTableNames is a native-naming option; GORM's plurals are unaffected.
	orm.UsePluralTableNames(true)
	t.Cleanup(func() { orm.UsePluralTableNames(false) })
	if got := tableOf[HAProxyHTTPSRule](t); got != "ha_proxy_http_s_rules" {
		t.Errorf("GormNaming with plural option = %q", got)
	}
	orm.UseNamingStrategy(orm.NativeNaming)
	if got := tableOf[HAProxyHTTPSRule](t); got != "haproxy_httpsrules" {
		t.Errorf("native plural table name = %q, want haproxy_httpsrules (unchanged)", got)
	}
}

// APIClient / APIToken are untagged: their key columns follow the strategy.
type APIClient struct {
	ID     int64
	Tokens []APIToken
}

type APIToken struct {
	ID          int64
	APIClientID int64
	APIClient   APIClient
}

func TestRelationKeysFollowNaming(t *testing.T) {
	for _, tc := range []struct {
		strategy orm.NamingStrategy
		fk       string
	}{
		{orm.NativeNaming, "apiclient_id"},
		{orm.GormNaming, "api_client_id"},
	} {
		orm.UseNamingStrategy(tc.strategy)
		tok, err := orm.SchemaOf[APIToken]()
		if err != nil {
			t.Fatalf("strategy %d: %v", tc.strategy, err)
		}
		if rel := tok.Relations["APIClient"]; rel == nil || rel.Kind != orm.RelBelongsTo || rel.OwnerKey != tc.fk {
			t.Errorf("strategy %d: belongs-to = %+v, want owner key %q", tc.strategy, rel, tc.fk)
		}
		cl, err := orm.SchemaOf[APIClient]()
		if err != nil {
			t.Fatalf("strategy %d: %v", tc.strategy, err)
		}
		if rel := cl.Relations["Tokens"]; rel == nil || rel.Kind != orm.RelHasMany || rel.TargetKey != tc.fk {
			t.Errorf("strategy %d: has-many = %+v, want target key %q", tc.strategy, rel, tc.fk)
		}
	}
	orm.UseNamingStrategy(orm.NativeNaming)
}

type misshapedTag struct {
	ID int64 `orm:"pk"`
}

func TestSchemaRejectsMisshapedTag(t *testing.T) {
	_, err := orm.SchemaOf[misshapedTag]()
	want := `orm: model misshapedTag: field ID: the first orm tag token is the column name; did you mean orm:"id,pk"? (for a column named "pk", write orm:"column:pk")`
	if err == nil || err.Error() != want {
		t.Errorf("SchemaOf error =\n %v\nwant\n %s", err, want)
	}
}
