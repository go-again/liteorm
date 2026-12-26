package query

import (
	"context"
	"database/sql"
	"reflect"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/typedarg"
)

type status string

type address struct{ City string }

type assigned struct {
	ID      int64          `orm:"id,pk"`
	Name    string         `orm:"name"`
	Nick    *string        `orm:"nick"`
	Status  status         `orm:"status"`
	On      bool           `orm:"is_on"`
	Small   uint8          `orm:"small"`
	Price   float64        `orm:"price"`
	At      time.Time      `orm:"at"`
	Seen    sql.NullTime   `orm:"seen"`
	Count   sql.Null[int]  `orm:"count"`
	Blob    []byte         `orm:"blob"`
	Extra   any            `orm:"extra"`
	Tags    []string       `orm:"tags,codec:json"`
	Home    address        `orm:"home,codec:json"`
	Work    *address       `orm:"work,codec:json"`
	Login   time.Time      `orm:"login,codec:unixtime"`
	Missing map[string]int `orm:"missing,codec:unregistered_codec"`
}

func (assigned) TableName() string { return "assigned" }

// set builds an UPDATE of assigned with a and returns its SQL and arguments.
func set(d dialect.Dialect, a ...Assignment) (string, []any, error) {
	up, err := Update[assigned](mockSession{d: d}).Set(a...).Where("1 = 1").resolved()
	if err != nil {
		return "", nil, err
	}
	return up.Build(d)
}

func TestAssignments(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	nick := "n"
	for _, c := range []struct {
		a    Assignment
		want string
		args []any
	}{
		{Col[string]("name").To("x"), `"name" = ?`, []any{"x"}},
		{Col[string]("nick").To("x"), `"nick" = ?`, []any{"x"}},
		{Col[*string]("nick").To(&nick), `"nick" = ?`, []any{&nick}},
		{Col[*string]("nick").To(nil), `"nick" = ?`, []any{(*string)(nil)}},
		{Col[string]("nick").ToNull(), `"nick" = ?`, []any{nil}},
		{Col[time.Time]("seen").ToNull(), `"seen" = ?`, []any{nil}},
		{Col[[]byte]("blob").ToNull(), `"blob" = ?`, []any{nil}},
		{Col[string]("name").ToExpr("NULL"), `"name" = NULL`, nil},
		{Col[string]("name").ToExpr("upper(?)", "x"), `"name" = upper(?)`, []any{"x"}},
		{Col[float64]("price").ToExpr("? * ? + small", Col[float64]("price"), 2), `"price" = "price" * ? + small`, []any{2}},
		{Col[float64]("price").ToExpr("?", Col[int]("hidden").Unvalidated().Of("src")), `"price" = "src"."hidden"`, nil},
		{Col[uint8]("small").Inc(2), `"small" = "small" + ?`, []any{uint8(2)}},
		{Col[float64]("price").Dec(0.5), `"price" = "price" - ?`, []any{0.5}},
		{Col[int]("price").Inc(1), `"price" = "price" + ?`, []any{1}},
		{Col[int]("count").Of("assigned").Inc(1), `"count" = "assigned"."count" + ?`, []any{1}},
		{Col[int]("hidden").Unvalidated().To(1), `"hidden" = ?`, []any{1}},
		// Through the field's codec, as an insert stores it.
		{Col[[]string]("tags").To([]string{"a"}), `"tags" = ?`, []any{`["a"]`}},
		{Col[any]("tags").To([]string{"a"}), `"tags" = ?`, []any{`["a"]`}},
		{Col[address]("home").To(address{"Oslo"}), `"home" = ?`, []any{`{"City":"Oslo"}`}},
		{Col[address]("work").To(address{"Oslo"}), `"work" = ?`, []any{`{"City":"Oslo"}`}},
		{Col[*address]("work").To(nil), `"work" = ?`, []any{nil}},
		{Col[time.Time]("login").To(at), `"login" = ?`, []any{at.Unix()}},
	} {
		q, args, err := set(sqlgen.SQLite, c.a)
		if err != nil {
			t.Errorf("%s: %v", c.want, err)
			continue
		}
		if want := `UPDATE "assigned" SET ` + c.want + ` WHERE 1 = 1`; q != want || !reflect.DeepEqual(args, c.args) && len(args)+len(c.args) > 0 {
			t.Errorf("got  %s %#v\nwant %s %#v", q, args, want, c.args)
		}
	}
}

// zeroNulls is a session that reads NULL as zero.
type zeroNulls struct{ mockSession }

func (zeroNulls) NullAsZero() bool { return true }

// TestAssignNull: NULL goes to a column of a plain field where a read takes it for zero or
// an insert stores it by default:null, but not to a key or a notnull column, in an update
// and in the assignments of an upsert.
func TestAssignNull(t *testing.T) {
	type model struct {
		ID      int64     `orm:"id,pk"`
		Name    string    `orm:"name"`
		Kept    string    `orm:"kept,notnull"`
		Mail    string    `gorm:"default:null"`
		Sub     string    `orm:"sub,default:(NULL)"`
		Must    string    `gorm:"not null;default:null"`
		Default string    `orm:"def,default:nullable"`
		Home    address   `orm:"home,codec:json"`
		At      time.Time `orm:"at,codec:unixtime"`
	}
	plain, zero := mockSession{d: sqlgen.SQLite}, zeroNulls{mockSession{d: sqlgen.SQLite}}
	field := func(col string) string { return `column "` + col + `" of table "model" cannot be set to NULL: ` }
	const cannotRead = "its field cannot read one: make it a pointer or a sql.Null type, give it default:null, or read NULL as zero with liteorm.WithNullAsZero"
	for _, c := range []struct {
		a           Assignment
		plain, zero string // the error, "" for none
	}{
		{Col[string]("name").ToNull(), field("name") + cannotRead, ""},
		{Col[*string]("name").To(nil), field("name") + cannotRead, ""},
		{Col[sql.NullString]("name").To(sql.NullString{}), field("name") + cannotRead, ""},
		{Col[address]("home").ToNull(), field("home") + cannotRead, ""},
		{Col[*address]("home").To(nil), field("home") + cannotRead, ""},
		{Col[*time.Time]("at").To(nil), field("at") + cannotRead, ""},
		{Col[string]("def").ToNull(), field("def") + cannotRead, ""},
		{Col[string]("mail").ToNull(), "", ""},
		{Col[*string]("mail").To(nil), "", ""},
		{Col[string]("sub").ToNull(), "", ""},
		{Col[string]("must").ToNull(), field("must") + "it is declared notnull", field("must") + "it is declared notnull"},
		{Col[string]("kept").ToNull(), field("kept") + "it is declared notnull", field("kept") + "it is declared notnull"},
		{Col[*string]("kept").To(nil), field("kept") + "it is declared notnull", field("kept") + "it is declared notnull"},
		{Col[int64]("id").ToNull(), field("id") + "it is part of the primary key", field("id") + "it is part of the primary key"},
	} {
		for want, s := range map[*string]liteorm.Session{&c.plain: plain, &c.zero: zero} {
			up, err := Update[model](s).Set(c.a).Where("1 = 1").resolved()
			var set []sqlgen.SetClause
			if err == nil {
				set = up.Set
			}
			check := func(kind string, set []sqlgen.SetClause, err error) {
				switch {
				case *want != "":
					if err == nil || err.Error() != "query: "+*want {
						t.Errorf("%s on %T: %v, want %s", kind, s, err, *want)
					}
				case err != nil:
					t.Errorf("%s of %s on %T: %v", kind, c.a.col.name, s, err)
				default:
					if v := reflect.ValueOf(set[0].Arg); v.IsValid() && !isNull(set[0].Arg) {
						t.Errorf("%s of %s on %T binds %#v, want NULL", kind, c.a.col.name, s, set[0].Arg)
					}
				}
			}
			check("update", set, err)
			ins, err := NewRepo[model](s).core.upsert(OnConflict("id").Set(c.a))
			set = nil
			if err == nil {
				set = ins.OnConflict.Set
			}
			check("upsert", set, err)
		}
	}
}

// TestAssignmentsRefused: an assignment that does not fit the model fails when
// the statement is built.
func TestAssignmentsRefused(t *testing.T) {
	for _, c := range []struct {
		a    Assignment
		want string
	}{
		{Assignment{}, "empty Assignment"},
		{Col[int]("nope").To(1), `unknown column "nope"`},
		{Col[int]("nope").ToNull(), `unknown column "nope"`},
		{Col[int]("nope").ToExpr("1"), `unknown column "nope"`},
		{Col[int]("nope").Inc(1), `unknown column "nope"`},
		{Col[string]("name").Of("other").To("x"), `of "other"`},
		{Col[int]("is_on").To(5), "is a bool field"},
		{Col[string]("is_on").To("maybe"), "is a bool field"},
		{Col[string]("name").ToNull(), "cannot be set to NULL"},
		{Col[bool]("is_on").ToNull(), "cannot be set to NULL"},
		{Col[time.Time]("at").ToNull(), "cannot be set to NULL"},
		{Col[int64]("id").ToNull(), "cannot be set to NULL"},
		{Col[address]("home").ToNull(), "cannot be set to NULL"},
		{Col[*string]("name").To(nil), "cannot be set to NULL"},
		{Col[sql.NullString]("name").To(sql.NullString{}), "cannot be set to NULL"},
		{Col[string]("name").ToExpr(""), "has no expression"},
		{Col[string]("name").ToExpr("?", Col[int]("nope")), `unknown column "nope"`},
		{Col[string]("name").ToExpr("?", Col[int]("nope").Proposed()), `unknown column "nope"`},
		{Col[string]("name").ToExpr("?", Col[string]("name").Proposed()), "only an upsert has"},
		{Col[string]("name").ToExpr("upper(name)", Col[string]("name")), "fewer ? markers"},
		{Col[string]("name").Inc("x"), "by a number, not a string"},
		{Col[*int]("small").Inc(nil), "by a number, not a NULL"},
		{Col[int]("name").Inc(1), "its field is a string"},
		{Col[float64]("small").Inc(0.5), "is a uint8 field"},
		{Col[int]("login").Inc(1), "stored through a codec"},
		{Col[string]("tags").To("a"), "is a []string field"},
		{Col[any]("tags").To(1), "is not a value of the field"},
		{Col[map[string]int]("tags").To(nil), "is not a value of the field"},
		{Col[map[string]int]("missing").To(map[string]int{"a": 1}), "is not registered"},
	} {
		_, _, err := set(sqlgen.SQLite, c.a)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("err = %v, want it to contain %q", err, c.want)
		}
	}
}

// TestColumnTypeChecked: a column token whose V is another kind of value than
// the field fails when the query is built, in a filter as in an assignment.
func TestColumnTypeChecked(t *testing.T) {
	sess := mockSession{d: sqlgen.Postgres}
	now := time.Now()
	for name, p := range map[string]Predicate{
		"string on bool":         Col[string]("is_on").Eq("1"),
		"int on bool":            Col[int]("is_on").Eq(1),
		"bool on int":            Col[bool]("small").Eq(true),
		"int on string":          Col[int]("name").In(1, 2),
		"string on time":         Col[string]("at").Gt("2026-01-01"),
		"int on time":            Col[int64]("at").Lt(5),
		"time on string":         Col[time.Time]("name").Ne(now),
		"float on int":           Col[float64]("small").Eq(1.5),
		"string on bytes":        Col[string]("blob").Eq("x"),
		"string on Null":         Col[string]("seen").Eq("x"),
		"Null string on time":    Col[sql.NullString]("seen").Eq(sql.NullString{}),
		"string on codec struct": Col[string]("home").Eq("{}"),
		"stored form of a codec": Col[int64]("login").Eq(5),
		"nested":                 Not(Or(Col[int]("small").Eq(1), And(Col[int]("is_on").Eq(1), Col[string]("name").Eq("x")))),
	} {
		_, _, err := Select[assigned](sess).Filter(p).buildSQL()
		if err == nil || !strings.Contains(err.Error(), "value does not fit") {
			t.Errorf("%s: err = %v, want the mismatch", name, err)
		}
		if _, err := Delete[assigned](sess).Filter(p).resolved(); err == nil {
			t.Errorf("%s: Delete accepted it", name)
		}
		outer := Select[assigned](sess).Filter(Col[int64]("id").InQuery(Select[assigned](sess).Project("id").Filter(p)))
		if _, _, err := outer.buildSQL(); err == nil || !strings.Contains(err.Error(), "value does not fit") {
			t.Errorf("%s in a subquery: err = %v, want the mismatch", name, err)
		}
	}
	for name, p := range map[string]Predicate{
		"named string":           Col[string]("status").Eq("x"),
		"its own named string":   Col[status]("status").Eq("x"),
		"another width":          Col[int64]("small").Eq(1),
		"signed for unsigned":    Col[int8]("small").Eq(1),
		"int on float":           Col[int]("price").Gt(1),
		"pointer":                Col[*bool]("is_on").Eq(new(bool)),
		"Null":                   Col[sql.NullBool]("is_on").Eq(sql.NullBool{}),
		"base of a Null":         Col[int]("count").Eq(1),
		"any":                    Col[any]("is_on").Eq(5),
		"any field":              Col[int]("extra").Eq(5),
		"pattern on a number":    Col[int]("small").Like("1%"),
		"pattern on codec text":  Col[[]string]("tags").Contains("a"),
		"string token, pattern":  Col[string]("tags").Contains("a"),
		"null check":             Col[string]("is_on").IsNull(),
		"unvalidated":            Col[string]("is_on").Unvalidated().Eq("1"),
		"column of another name": Col[string]("is_on").Of("other").Eq("1"),
	} {
		if _, _, err := Select[assigned](sess).Filter(p).buildSQL(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestCodecPredicates: a value compared with a codec'd column is bound in its
// stored form, and an order comparison needs a codec whose form orders.
func TestCodecPredicates(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, c := range []struct {
		p    Predicate
		want []any
	}{
		{Col[[]string]("tags").Eq([]string{"a"}), []any{`["a"]`}},
		{Col[address]("home").In(address{"A"}, address{"B"}), []any{`{"City":"A"}`, `{"City":"B"}`}},
		{Col[address]("work").Ne(address{"A"}), []any{`{"City":"A"}`}},
		{Col[time.Time]("login").Gt(at), []any{at.Unix()}},
		{Col[sql.NullTime]("login").Eq(sql.NullTime{Time: at, Valid: true}), []any{at.Unix()}},
		{Col[string]("tags").Contains(`"a"`), []any{`%"a"%`}},
	} {
		if q, args := renderFor[assigned](t, c.p, sqlgen.SQLite); !reflect.DeepEqual(args, c.want) {
			t.Errorf("%s binds %#v, want %#v", q, args, c.want)
		}
	}
	_, _, err := Select[assigned](mockSession{d: sqlgen.SQLite}).Filter(Col[[]string]("tags").Gt(nil)).buildSQL()
	if err == nil || !strings.Contains(err.Error(), "cannot be compared for order") {
		t.Errorf("Gt on a json column: err = %v", err)
	}
}

type declared struct {
	Code string       `orm:"code,pk,type:varchar(10)"`
	At   time.Time    `orm:"at,type:datetime"`
	Gone sql.NullTime `gorm:"column:gone;type:smalldatetime"`
	Tags []string     `orm:"tags,codec:json,type:varchar(200)"`
	Note string       `orm:"note,type:nvarchar(50)"`
	When time.Time    `orm:"when"`
}

func (declared) TableName() string { return "declared" }

// TestDeclaredTypesMarkArguments: on a dialect whose backend binds by the
// column's declared type, every value of such a column is marked with it and with
// its role: in filters, assignments, inserts and key lookups. Any other dialect gets the plain
// values.
func TestDeclaredTypesMarkArguments(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 1, 2, 3, 4, 5, 123e6, time.UTC)
	const written, compared = typedarg.Written, typedarg.Compared
	tm := func(r typedarg.Role) any { return typedarg.Arg{Role: r, V: at} }
	dt := func(r typedarg.Role) any { return typedarg.Arg{Kind: typedarg.DateTime, Role: r, V: at} }
	vc := func(r typedarg.Role, s string) any { return typedarg.Arg{Kind: typedarg.VarChar, Role: r, V: s} }
	row := declared{Code: "a", At: at, Gone: sql.NullTime{Time: at, Valid: true}, Tags: []string{"x"}, Note: "n", When: at}
	run := map[string]struct {
		do   func(s *fakeSession) error
		want []any
	}{
		"filters": {func(s *fakeSession) error {
			_, err := Select[declared](s).Filter(
				Col[time.Time]("at").Gt(at), Col[string]("code").In("a", "b"), Col[string]("code").HasPrefix("a"),
				Col[string]("note").Eq("n"), Col[time.Time]("when").Eq(at), Col[string]("code").Of("other").Eq("a"),
			).Where("at = ?", at).All(ctx)
			return err
		}, []any{tm(compared), dt(compared), vc(compared, "a"), vc(compared, "b"), vc(compared, "a%"), "n", tm(compared), "a"}},
		"assignments": {func(s *fakeSession) error {
			_, err := Update[declared](s).Set(Col[time.Time]("at").To(at), Col[time.Time]("gone").To(at), Col[[]string]("tags").To([]string{"x"}), Col[time.Time]("gone").ToNull()).
				Filter(Col[string]("code").Eq("a")).Exec(ctx)
			return err
		}, []any{dt(written), dt(written), vc(written, `["x"]`), nil, vc(compared, "a")}},
		"insert": {func(s *fakeSession) error { return NewRepo[declared](s).Insert(ctx, &row) },
			[]any{vc(written, "a"), dt(written), dt(written), vc(written, `["x"]`), "n", tm(written)}},
		"insert many": {func(s *fakeSession) error { return NewRepo[declared](s).InsertMany(ctx, []declared{row}) },
			[]any{vc(written, "a"), dt(written), dt(written), vc(written, `["x"]`), "n", tm(written)}},
		"upsert": {func(s *fakeSession) error { return NewRepo[declared](s).Upsert(ctx, &row, OnConflict("code")) },
			[]any{vc(compared, "a"), dt(written), dt(written), vc(written, `["x"]`), "n", tm(written)}},
		"update": {func(s *fakeSession) error { return NewRepo[declared](s).Update(ctx, &row) },
			[]any{dt(written), dt(written), vc(written, `["x"]`), "n", tm(written), vc(compared, "a")}},
		"delete": {func(s *fakeSession) error { return NewRepo[declared](s).Delete(ctx, "a") }, []any{vc(compared, "a")}},
		"get": {func(s *fakeSession) error {
			_, _ = NewRepo[declared](s).Get(ctx, "a") // no row
			return nil
		}, []any{vc(compared, "a")}},
	}
	for name, c := range run {
		s := &fakeSession{d: sqlgen.MSSQL, affected: 1}
		if err := c.do(s); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !reflect.DeepEqual(s.args[0], c.want) {
			t.Errorf("%s binds\n %#v, want\n %#v", name, s.args[0], c.want)
		}
		s = &fakeSession{d: sqlgen.MySQL, affected: 1}
		if err := c.do(s); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		for _, a := range s.args[0] {
			if _, ok := a.(typedarg.Arg); ok {
				t.Errorf("%s: MySQL gets the marked argument %#v", name, a)
			}
		}
	}
}
