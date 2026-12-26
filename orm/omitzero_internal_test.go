package orm

import (
	"context"
	"database/sql"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"liteorm.org/internal/sqlgen"
	"liteorm.org/query"
)

type ozLevel int32

// Which defaults an insert writes itself, for a zero value, and which it leaves to the
// server.
func TestZeroDefaults(t *testing.T) {
	for _, tc := range []struct {
		field any // a zero value of the field's type
		tag   string
		kind  defaultKind
		want  any // the field's value, for a defaultValue
	}{
		{false, `gorm:"default:true"`, defaultValue, true},
		{false, `gorm:"default:'1'"`, defaultValue, true},
		{false, `gorm:"default:on"`, defaultExpr, nil},
		{int64(0), `gorm:"default: 18 "`, defaultValue, int64(18)},
		{int8(0), `gorm:"default:-3"`, defaultValue, int8(-3)},
		{int8(0), `gorm:"default:300"`, defaultExpr, nil},
		{uint16(0), `gorm:"default:7"`, defaultValue, uint16(7)},
		{uint16(0), `gorm:"default:-7"`, defaultExpr, nil},
		{ozLevel(0), `gorm:"default:2"`, defaultValue, ozLevel(2)},
		{int(0), `gorm:"default:nextval('s')"`, defaultExpr, nil},
		{float32(0), `gorm:"default:1.5"`, defaultValue, float32(1.5)},
		{"", `gorm:"default:active"`, defaultValue, "active"},
		{"", `gorm:"default:'it''s'"`, defaultValue, "it's"},
		{"", `gorm:"default:'a\\nb'"`, defaultExpr, nil}, // an escape on some servers
		{"", `gorm:"default:'a'::text"`, defaultExpr, nil},
		{"", `gorm:"default:'"`, defaultExpr, nil},
		{"", `gorm:"default:(gen_random_uuid())"`, defaultExpr, nil},
		{"", `gorm:"default:gen_random_uuid()"`, defaultExpr, nil},
		{"", `gorm:"default:'f(x)'"`, defaultValue, "f(x)"},
		{"", `gorm:"default:NULL"`, defaultNull, nil},
		{"", `orm:"f,default:null,omitzero"`, defaultNull, nil},
		{"", `gorm:"default:(null)"`, defaultNull, nil},
		{(*string)(nil), `gorm:"default:x"`, defaultValue, new("x")},
		{(*int)(nil), `gorm:"default:null"`, defaultNull, nil},
		{sql.NullString{}, `gorm:"default:x"`, defaultValue, sql.NullString{String: "x", Valid: true}},
		{sql.Null[int64]{}, `gorm:"default:4"`, defaultValue, sql.Null[int64]{V: 4, Valid: true}},
		{time.Time{}, `gorm:"default:'2020-01-01'"`, defaultExpr, nil},
		{[]byte(nil), `gorm:"default:'x'"`, defaultExpr, nil},
		{"", `gorm:"default:x;serializer:json"`, defaultExpr, nil},
		{"", `orm:"f,default:x,omitzero"`, defaultValue, "x"},
	} {
		s, err := SchemaOfType(reflect.StructOf([]reflect.StructField{
			{Name: "ID", Type: reflect.TypeFor[int64]()},
			{Name: "F", Type: reflect.TypeOf(tc.field), Tag: reflect.StructTag(tc.tag)},
		}))
		if err != nil {
			t.Errorf("%T %s: %v", tc.field, tc.tag, err)
			continue
		}
		f := s.Fields[1]
		if !f.OmitZero || f.zeroDefault.kind != tc.kind {
			t.Errorf("%T %s: OmitZero %v, kind %d; want kind %d", tc.field, tc.tag, f.OmitZero, f.zeroDefault.kind, tc.kind)
			continue
		}
		if tc.kind == defaultValue {
			got := reflect.New(f.goType).Elem()
			if !setDefault(got, f.zeroDefault.value) || !reflect.DeepEqual(got.Interface(), tc.want) {
				t.Errorf("%T %s: the field gets %v, want %v", tc.field, tc.tag, got, tc.want)
			}
		}
	}
	for _, tag := range []string{`gorm:"default:"`, `gorm:"default:x;omitzero:false"`, `gorm:"omitzero"`, `gorm:"size:3"`, `orm:"f,default:x"`, `gorm:"default:x" orm:"f,default:x"`} {
		s, err := SchemaOfType(permModel(tag))
		if err != nil || s.Fields[1].OmitZero {
			t.Errorf("%s: OmitZero %v, %v; want it off", tag, err == nil, err)
		}
	}
	if _, err := SchemaOfType(permModel(`orm:"f,omitzero"`)); err == nil || !strings.Contains(err.Error(), "field F: omitzero needs a default:") {
		t.Errorf("omitzero without a default: %v", err)
	}
}

type ozRow struct {
	ID        int64
	Slug      string    `orm:"slug,unique"`
	Level     int64     `gorm:"default:3"`
	Mail      string    `gorm:"default:null"`
	Token     string    `gorm:"default:(token())"`
	CreatedAt time.Time `gorm:"autoCreateTime;default:CURRENT_TIMESTAMP"`
}

func (ozRow) TableName() string { return "oz_rows" }

func TestOmitZeroStatements(t *testing.T) {
	ctx := t.Context()
	upsert := query.OnConflict("slug")
	for _, tc := range []struct {
		name  string
		run   func(*Repo[ozRow]) error
		stmts []string
	}{
		{"batch of rows with other columns", func(r *Repo[ozRow]) error {
			return r.CreateInBatches(ctx, []*ozRow{{}, {}, {Token: "t"}, {}}, 0)
		}, []string{
			"INSERT INTO `oz_rows` (`slug`, `level`, `mail`, `created_at`) VALUES (?, ?, ?, ?), (?, ?, ?, ?)",
			"INSERT INTO `oz_rows` (`slug`, `level`, `mail`, `token`, `created_at`) VALUES (?, ?, ?, ?, ?)",
			"INSERT INTO `oz_rows` (`slug`, `level`, `mail`, `created_at`) VALUES (?, ?, ?, ?)",
		}},
		{"upsert keeps the row's own value", func(r *Repo[ozRow]) error { return r.Upsert(ctx, &ozRow{}, upsert) }, []string{
			"INSERT INTO `oz_rows` (`slug`, `level`, `mail`, `created_at`) VALUES (?, ?, ?, ?) ON DUPLICATE KEY UPDATE `level` = VALUES(`level`), `mail` = VALUES(`mail`), `created_at` = VALUES(`created_at`)",
		}},
		{"upsert of a named column", func(r *Repo[ozRow]) error { return r.Upsert(ctx, &ozRow{}, upsert.DoUpdate("token")) }, []string{
			"INSERT INTO `oz_rows` (`slug`, `level`, `mail`, `created_at`) VALUES (?, ?, ?, ?) ON DUPLICATE KEY UPDATE `token` = VALUES(`token`)",
		}},
		{"upsert with nothing left to update", func(r *Repo[ozRow]) error {
			return r.Select("slug", "token").Upsert(ctx, &ozRow{}, upsert)
		}, []string{
			"INSERT INTO `oz_rows` (`slug`) VALUES (?) ON DUPLICATE KEY UPDATE `slug` = `slug`",
		}},
		{"upsert on a column the server fills", func(r *Repo[ozRow]) error { return r.Upsert(ctx, &ozRow{}, query.OnConflict("token")) }, []string{
			"INSERT INTO `oz_rows` (`slug`, `level`, `mail`, `created_at`) VALUES (?, ?, ?, ?)",
		}},
		{"select", func(r *Repo[ozRow]) error { return r.Select("slug").Create(ctx, &ozRow{}) }, []string{
			"INSERT INTO `oz_rows` (`slug`) VALUES (?)",
		}},
	} {
		sess := &recordSession{d: sqlgen.MySQL}
		if err := tc.run(NewRepo[ozRow](sess)); err != nil || !reflect.DeepEqual(sess.stmts, tc.stmts) {
			t.Errorf("%s: %v\n got %q\nwant %q", tc.name, err, sess.stmts, tc.stmts)
		}
	}

	sess := &recordSession{d: sqlgen.MySQL}
	v := ozRow{}
	if err := NewRepo[ozRow](sess).Create(ctx, &v); err != nil {
		t.Fatal(err)
	}
	if got := sess.args[0]; got[1] != int64(3) || got[2] != nil || got[3] != v.CreatedAt {
		t.Errorf("bound %v", got)
	}
	if v.Level != 3 || v.Mail != "" || v.CreatedAt.IsZero() {
		t.Errorf("the model is %+v", v)
	}
	sess = &recordSession{d: sqlgen.MSSQL}
	if err := NewRepo[ozRow](sess).Upsert(ctx, &ozRow{}, upsert.DoUpdate("level", "token")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sess.stmts[0], "UPDATE SET tgt.[level] = src.[level], tgt.[token] = DEFAULT") {
		t.Errorf("MERGE is %s", sess.stmts[0])
	}
}

// Which models have an auto-increment key that an insert writes when it is set.
func TestOmitZeroKey(t *testing.T) {
	type (
		base struct {
			ID uint `gorm:"primaryKey"`
		}
		bare  struct{ ID uint }
		sized struct {
			Name string `gorm:"size:40"`
		}
		plain struct{ Name string }
	)
	for _, tc := range []struct {
		model any
		want  []string // CreateColumns
	}{
		{struct{ ID uint }{}, nil},
		{struct {
			ID uint `orm:"id,pk"`
		}{}, nil},
		{struct {
			ID uint `orm:"id,omitzero"`
		}{}, []string{"id"}},
		{struct {
			Code *int32 `orm:"code,pk,omitzero"`
		}{}, []string{"code"}},
		{struct {
			ID uint `orm:"id,pk,default:7,omitzero"`
		}{}, []string{"id"}},
		{struct {
			ID uint `gorm:"primaryKey;autoIncrement"`
		}{}, []string{"id"}},
		{struct{ base }{}, []string{"id"}},
		{struct {
			ID uint `gorm:"primaryKey;omitzero:false"`
		}{}, nil},
		{struct {
			ID uint `gorm:"primaryKey;->"`
		}{}, nil},
		{struct {
			ID uint `gorm:"primaryKey" orm:"id,pk"`
		}{}, nil},

		// A key without a tag of its own goes by the gorm tags of the other columns.
		{struct {
			ID   uint   `json:"id"`
			Name string `gorm:"size:40"`
		}{}, []string{"id", "name"}},
		{struct {
			ID   *int64
			Name string `gorm:"<-:create"`
		}{}, []string{"id", "name"}},
		{struct {
			ID   uint
			Name string `gorm:"-:migration"`
		}{}, []string{"id", "name"}},
		{struct {
			ID   uint
			Name string `db:"title" gorm:"size:40"`
		}{}, []string{"id", "title"}},
		{struct {
			ID uint
			sized
		}{}, []string{"id", "name"}},
		{struct {
			bare
			Name string `gorm:"size:40"`
		}{}, []string{"id", "name"}},
		{struct {
			ID   uint
			Name string `gorm:"-"`
		}{}, nil},
		{struct {
			ID   uint
			Name string `gorm:"size:40" orm:"name"`
		}{}, []string{"name"}},
		{struct {
			ID   uint
			Home plain `gorm:"embedded;embeddedPrefix:home_"`
		}{}, []string{"home_name"}},
		{struct {
			ID    uint
			Kin   *base `gorm:"foreignKey:KinID"`
			KinID uint
		}{}, []string{"kin_id"}},
		{struct {
			ID   uint   `orm:"id"`
			Name string `gorm:"size:40"`
		}{}, []string{"name"}},
		{struct {
			ID   uint   `db:"id"`
			Name string `gorm:"size:40"`
		}{}, []string{"name"}},
	} {
		s, err := SchemaOfType(reflect.TypeOf(tc.model))
		if err != nil {
			t.Errorf("%T: %v", tc.model, err)
			continue
		}
		if got := s.CreateColumns(); !slices.Equal(got, tc.want) || slices.Contains(s.UpdateColumns(), s.PK.Column) {
			t.Errorf("%T: an insert writes %q and an update %q, want %q and no key", tc.model, got, s.UpdateColumns(), tc.want)
		}
	}

	s, err := SchemaOfType(reflect.TypeOf(struct {
		A int `gorm:"primaryKey"`
		B int `gorm:"primaryKey"`
	}{}))
	if err != nil || s.PKs[0].OmitZero || s.PKs[1].OmitZero {
		t.Errorf("a composite key has OmitZero: %v", err)
	}
	s, err = SchemaOfType(reflect.TypeOf(struct {
		ID   string
		Name string `gorm:"size:40"`
	}{}))
	if err != nil || s.PK.OmitZero || !slices.Contains(s.CreateColumns(), "id") {
		t.Errorf("a string key has OmitZero, or isn't written: %v", err)
	}
	for _, model := range []any{
		struct {
			A int `orm:"a,pk,omitzero"`
			B int `orm:"b,pk"`
		}{},
		struct {
			ID string `orm:"id,pk,omitzero"`
		}{},
		struct {
			ID int `orm:"id,pk,noauto,omitzero"`
		}{},
	} {
		if _, err := SchemaOfType(reflect.TypeOf(model)); err == nil || !strings.Contains(err.Error(), "omitzero needs a default:") {
			t.Errorf("%T: %v, want an error", model, err)
		}
	}
}

// Whether a batch may take several statements, which decides that it runs in a
// transaction: rows that set the key and rows that leave it to the database do.
func TestSeveralStatements(t *testing.T) {
	type key struct {
		ID   int64 `orm:"id,omitzero"`
		Name string
	}
	s, err := SchemaOf[key]()
	if err != nil {
		t.Fatal(err)
	}
	cols := s.CreateColumns()
	for _, tc := range []struct {
		vs   []*key
		cols []string
		want bool
	}{
		{[]*key{{ID: 1}}, cols, false},
		{[]*key{{ID: 1}, {ID: 2}}, cols, false},
		{[]*key{{}, {}}, cols, false},
		{[]*key{{ID: 1}, {}}, cols, true},
		{[]*key{{ID: 1}, {}}, []string{"name"}, false},
		{[]*key{{}, {}}, []string{"id"}, true}, // each row is one of defaults
		{[]*key{{ID: 1}, {ID: 2}}, []string{"id"}, false},
	} {
		if got := severalStatements(s, new(modelHooks), structsOf(tc.vs), tc.cols); got != tc.want {
			t.Errorf("%d rows of %q: %v, want %v", len(tc.vs), tc.cols, got, tc.want)
		}
	}
	hs, err := SchemaOf[ozHooked]()
	if err != nil {
		t.Fatal(err)
	}
	if !severalStatements(hs, hooksOf(hs.Type, keySession{}), structsOf([]*ozHooked{{}, {}}), hs.CreateColumns()) {
		t.Error("a Before hook may set a key, and the batch would run outside a transaction")
	}
}

type ozHooked struct {
	ID   int64 `orm:"id,omitzero"`
	Name string
}

func (h *ozHooked) BeforeCreate(context.Context, *Event[ozHooked]) error { return nil }

// structsOf returns the structs that ptrs, a slice of pointers, point to.
func structsOf(ptrs any) []reflect.Value {
	var out []reflect.Value
	for _, p := range reflect.ValueOf(ptrs).Seq2() {
		out = append(out, p.Elem())
	}
	return out
}
