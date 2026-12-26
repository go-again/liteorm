package orm

import (
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

type boolDefaultDDL struct {
	ID    int64
	Word  bool   `orm:"c1,default:true"`
	One   bool   `orm:"c2,default:1"`
	QOne  bool   `orm:"c3,default:'1'"`
	QWord bool   `orm:"c4,default:'FALSE'"`
	QChar *bool  `orm:"c5,default:'t'"`
	Char  bool   `orm:"c6,default:f"`
	Int   bool   `orm:"c7,type:int,default:'true'"`
	Text  bool   `orm:"c8,type:varchar(5),default:'true'"`
	Bits  bool   `orm:"c9,type:bit(1),default:'0'"`
	Expr  bool   `orm:"c10,default:(1)"`
	Null  *bool  `orm:"c11,default:null"`
	Func  bool   `orm:"c12,default:is_on()"`
	Other bool   `orm:"c13,default:'yes'"`
	Count int64  `orm:"c14,default:1"`
	Str   string `orm:"c15,default:true"`
}

// TestBoolDefaultDDL: a spelling of true or false that works, and every default that is
// none, reaches the server as it is written.
func TestBoolDefaultDDL(t *testing.T) {
	s, err := SchemaOf[boolDefaultDDL]()
	if err != nil {
		t.Fatal(err)
	}
	rest := []string{"(1)", "null", "is_on()", "'yes'", "1", "'true'"}
	for d, want := range map[dialect.Dialect][]string{
		sqlgen.SQLite:   {"true", "1", "'1'", "0", "1", "0", "1", "'true'", "'0'"},
		sqlgen.Postgres: {"true", "true", "'1'", "'FALSE'", "'t'", "false", "1", "'true'", "'0'"},
		sqlgen.MySQL:    {"true", "1", "'1'", "0", "1", "0", "1", "'true'", "0"},
		sqlgen.MSSQL:    {"1", "1", "'1'", "'FALSE'", "1", "0", "1", "'true'", "'0'"},
	} {
		want = append(want, rest...)
		for i, f := range s.Fields[1:] {
			if got := defaultLiteral(f, d); got != want[i] {
				t.Errorf("%s: %s: DEFAULT %s, want %s", d.Name(), f.Column, got, want[i])
			}
			if sql := addColumnSQL(s.Table, f, d); !strings.Contains(sql, " DEFAULT "+want[i]) {
				t.Errorf("%s: %s", d.Name(), sql)
			}
		}
	}
}
