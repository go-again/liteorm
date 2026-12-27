package random_test

import (
	"database/sql"
	"reflect"
	"time"
)

// Item has a key that the database assigns, a unique column and a soft delete.
type Item struct {
	ID        int64         `orm:"id,pk"`
	Slug      string        `orm:"slug,unique,notnull"`
	Name      string        `orm:"name,notnull"`
	Qty       int64         `orm:"qty,notnull"`
	Score     int64         `orm:"score,notnull,default:7"`
	Price     *float64      `orm:"price"`
	Note      *string       `orm:"note"`
	Active    bool          `orm:"active,notnull"`
	Rank      sql.NullInt64 `orm:"rank"`
	CreatedAt time.Time     `orm:"created_at,notnull,autocreatetime"`
	UpdatedAt time.Time     `orm:"updated_at,notnull,autoupdatetime"`
	DeletedAt *time.Time    `orm:"deleted_at,soft_delete"`
}

func (Item) TableName() string { return "rnd_items" }

// Tag has a key of its own making and columns named like words of SQL.
type Tag struct {
	Code  string          `orm:"code,pk,size:80"`
	Order int64           `orm:"order,notnull"`
	Group *string         `orm:"group"`
	Label sql.NullString  `orm:"label,unique,size:80"`
	Owner int64           `orm:"owner,notnull,<-:create"`
	Ratio sql.NullFloat64 `orm:"ratio"`
	Open  *bool           `orm:"open"`
	Seen  sql.NullTime    `orm:"seen"`
}

func (Tag) TableName() string { return "rnd_tags" }

// Archive has the columns of Tag in a table of its own.
type Archive struct {
	Tag
}

func (Archive) TableName() string { return "rnd_archive" }

// Member has a composite key, a composite unique index and a soft delete.
type Member struct {
	Tenant  int64        `orm:"tenant,pk"`
	Num     int64        `orm:"num,pk"`
	Email   *string      `orm:"email,uniqueindex:member_email,size:80"`
	Team    int64        `orm:"team,notnull,uniqueindex:member_email"`
	Name    string       `orm:"name,notnull"`
	Level   *int64       `orm:"level"`
	Removed sql.NullTime `orm:"removed,soft_delete"`
}

func (Member) TableName() string { return "rnd_members" }

// Place is embedded twice in Gauge.
type Place struct {
	City string  `orm:"city,notnull"`
	Zip  *string `orm:"zip"`
}

// Meta is stored as JSON.
type Meta struct {
	A int      `json:"a"`
	B []string `json:"b"`
}

// Gauge has a key that may be given, defaults for zero values, embedded structs and a codec.
type Gauge struct {
	ID    int64   `orm:"id,pk,omitzero"`
	Name  string  `orm:"name,notnull,default:'none',omitzero"`
	Step  int64   `orm:"step,notnull,default:3,omitzero"`
	On    bool    `orm:"on,notnull,default:'1',omitzero"`
	Limit *int64  `orm:"limit,default:9,omitzero"`
	Home  Place   `orm:"embedded,embeddedprefix:home_"`
	Work  Place   `orm:"embedded,embeddedprefix:work_"`
	Meta  Meta    `orm:"meta,notnull,codec:json"`
	Extra *Meta   `orm:"extra,codec:json"`
	Value float64 `orm:"value,notnull"`
}

func (Gauge) TableName() string { return "rnd_gauges" }

// Edge has a column of every type and takes the extreme values of each.
type Edge struct {
	ID   int64               `orm:"id,pk"`
	I8   int8                `orm:"i8,notnull"`
	I16  *int16              `orm:"i16"`
	I32  sql.NullInt32       `orm:"i32"`
	I64  int64               `orm:"i64,notnull"`
	U8   uint8               `orm:"u8,notnull"`
	U16  *uint16             `orm:"u16"`
	U32  uint32              `orm:"u32,notnull"`
	F32  float32             `orm:"f32,notnull"`
	F64  *float64            `orm:"f64"`
	Text string              `orm:"text,notnull,size:max"`
	Str  sql.Null[string]    `orm:"str"`
	Raw  []byte              `orm:"raw"`
	Flag sql.NullBool        `orm:"flag"`
	At   time.Time           `orm:"at,notnull"`
	Due  *time.Time          `orm:"due"`
	Till sql.Null[time.Time] `orm:"till"`
}

func (Edge) TableName() string { return "rnd_edges" }

func modelFor[T any]() model { return modelOf[T]{schemaOf(reflect.TypeFor[T]())} }

var modelList = []model{modelFor[Item](), modelFor[Tag](), modelFor[Member](), modelFor[Gauge](), modelFor[Edge](), modelFor[Archive]()}

// models finds a model by its table. It is filled in init since the models refer to it.
var models = map[string]model{}

func init() {
	for _, m := range modelList {
		models[m.describe().table] = m
	}
}

// small tells whether the numbers of a column stay small enough to add them up.
func (s *schema) small(i int) bool {
	c := &s.cols[i]
	return s.typ != reflect.TypeFor[Edge]() && (c.kind == kindInt || c.kind == kindFloat)
}

func (s *schema) pickCols(ok func(i int, c *column) bool) []int {
	var out []int
	for i := range s.cols {
		if ok(i, &s.cols[i]) {
			out = append(out, i)
		}
	}
	return out
}
