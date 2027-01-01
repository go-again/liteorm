package conformance_test

import (
	"bytes"
	"context"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/gen"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// The models that gen.FromDB makes of the tables in TestGeneratedModelDefaults, but for the
// name of the table.

type gmdSQLite struct {
	ID    int64      `db:"id,pk"`
	N     *int64     `orm:"n,type:int,default:-7"`
	Q     *int64     `orm:"q,type:int,default:5"`
	F     *float64   `orm:"f,default:1.5e3"`
	Dec   *string    `orm:"dec,type:decimal,default:0.50"`
	Yes   bool       `orm:"yes,type:boolean,notnull,default:true"`
	No    bool       `orm:"no,type:boolean,notnull,default:false"`
	Odd   *bool      `orm:"odd,type:boolean"`
	Word  string     `orm:"word,notnull,default:draft"`
	Num   *string    `orm:"num,default:12"`
	Frac  *string    `db:"frac"`
	Empty *string    `orm:"empty,default:''"`
	Space *string    `orm:"space,default:' a '"`
	Call  *string    `orm:"call,default:'now()'"`
	Null  *string    `orm:"null,default:'null'"`
	Own   *string    `orm:"own,default:it's: é; \"x\""`
	Start *string    `orm:"start,default:'''x'''"`
	Comma *string    `db:"comma"`
	Back  *string    `db:"back"`
	Gorm  *string    `db:"gorm" gorm:"type:varchar(1,2);default:a\\;b;omitzero:false"`
	Expr  *string    `db:"expr"`
	None  *string    `db:"none"`
	At    *time.Time `orm:"at,type:datetime"`
}

type gmdPostgres struct {
	ID    int64      `db:"id,pk"`
	N     *int64     `orm:"n,type:integer,default:-7"`
	Q     *int64     `orm:"q,default:5"`
	F     *float64   `orm:"f,default:-1.5"`
	Dec   *string    `db:"dec" gorm:"type:numeric(10,2);default:0.50;omitzero:false"`
	Neg   *string    `orm:"neg,type:numeric,default:-1.5"`
	Yes   bool       `orm:"yes,notnull,default:true"`
	No    bool       `orm:"no,notnull,default:false"`
	Word  string     `orm:"word,type:varchar(20),notnull,default:draft"`
	Num   *string    `orm:"num,default:12"`
	Fixed *string    `orm:"fixed,type:char(3),default:ab"`
	Cut   *string    `db:"cut"`
	Empty *string    `orm:"empty,default:''"`
	Space *string    `orm:"space,default:' a '"`
	Call  *string    `orm:"call,default:'now()'"`
	Null  *string    `orm:"null,default:'null'"`
	Own   *string    `orm:"own,default:it's: é; \"x\""`
	Cast  *string    `orm:"cast,default:a::b"`
	Comma *string    `db:"comma"`
	Back  *string    `db:"back"`
	UUID  *string    `orm:"uuid,type:uuid,default:00000000-0000-0000-0000-000000000001"`
	Doc   *string    `orm:"doc,type:jsonb,default:{}"`
	List  *string    `orm:"list,type:text[],default:{}"`
	Took  *string    `orm:"took,type:interval,default:1 day"`
	Expr  *string    `db:"expr"`
	Real  *float64   `db:"real"`
	Whole *float64   `db:"whole"`
	None  *string    `db:"none"`
	At    *time.Time `db:"at"`
	Blob  []byte     `db:"blob"`
}

type gmdMySQL struct {
	ID    int64    `orm:"id,pk,noauto,default:0"`
	N     *int64   `orm:"n,type:int,default:-7"`
	F     *float64 `orm:"f,default:1.5"`
	Big   *uint64  `orm:"big,type:bigint unsigned,default:18446744073709551615"`
	Dec   *string  `db:"dec" gorm:"type:decimal(10,2);default:0.50;omitzero:false"`
	Yes   int64    `orm:"yes,type:tinyint(1),notnull,default:1"`
	No    bool     `orm:"no,type:bit(1),notnull,default:false"`
	Bit   *bool    `orm:"bit,type:bit(1),default:true"`
	Real  *float64 `orm:"real,type:float,default:0.1"`
	Word  string   `orm:"word,type:varchar(20),notnull,default:draft"`
	Num   *string  `orm:"num,default:12"`
	Kind  *string  `db:"kind" gorm:"type:enum('a','b');default:b;omitzero:false"`
	Empty *string  `orm:"empty,default:''"`
	Space *string  `orm:"space,default:' a '"`
	Call  *string  `orm:"call,default:'uuid()'"`
	Null  *string  `orm:"null,default:'null'"`
	Own   *string  `orm:"own,default:it's: é; \"x\""`
	Both  *string  `orm:"both,default:'''a'' = ''b'''"`
	Comma *string  `db:"comma"`
	Back  *string  `db:"back"`
	Time  *string  `orm:"time,type:time,default:10:20:30"`
	Year  *int64   `orm:"year,type:year,default:2024"`
	Expr  *string  `db:"expr"`
	Sum   *string  `db:"sum"`
	Equal *string  `db:"equal"`
	None  *string  `db:"none"`
	Blob  []byte   `db:"blob"`
}

type gmdMSSQL struct {
	ID    int64      `db:"id,pk"`
	N     *int64     `orm:"n,type:int,default:-7"`
	Q     *int64     `orm:"q,default:5"`
	F     *float64   `orm:"f,default:1.5"`
	Dec   *string    `db:"dec" gorm:"type:decimal(10,2);default:0.50;omitzero:false"`
	Cash  *string    `orm:"cash,type:money"`
	Yes   bool       `orm:"yes,notnull,default:true"`
	No    bool       `orm:"no,notnull,default:false"`
	Word  string     `orm:"word,type:varchar(20),notnull,default:draft"`
	Num   *string    `orm:"num,default:12"`
	Empty *string    `orm:"empty,default:''"`
	Space *string    `orm:"space,default:' a '"`
	Call  *string    `orm:"call,default:'newid()'"`
	Null  *string    `orm:"null,default:'null'"`
	Own   *string    `orm:"own,default:it's: é; \"x\""`
	Wide  *string    `db:"wide"`
	Page  *string    `db:"page"`
	Comma *string    `db:"comma"`
	Back  *string    `db:"back"`
	Expr  *string    `db:"expr"`
	None  *string    `db:"none"`
	At    *time.Time `orm:"at,type:datetimeoffset"`
	Blob  []byte     `db:"blob"`
}

func (gmdSQLite) TableName() string   { return "gmd_new" }
func (gmdPostgres) TableName() string { return "gmd_new" }
func (gmdMySQL) TableName() string    { return "gmd_new" }
func (gmdMSSQL) TableName() string    { return "gmd_new" }

// TestGeneratedModelDefaults: the tags of a model that gen.FromDB makes of a table give a new
// one the same defaults, and its comment names those they leave out. An insert through the
// model stores a zero value as it is.
func TestGeneratedModelDefaults(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			switch b.db.Dialect().Name() {
			case "sqlite":
				checkDefaults[gmdSQLite](ctx, t, b.db, `id INTEGER PRIMARY KEY, n INT DEFAULT -7, q INT DEFAULT '5', f REAL DEFAULT 1.5e3, "dec" DECIMAL DEFAULT 0.50, yes BOOLEAN NOT NULL DEFAULT TRUE, no BOOLEAN NOT NULL DEFAULT 0, odd BOOLEAN DEFAULT 'true',
					word TEXT NOT NULL DEFAULT 'draft', num TEXT DEFAULT 12, frac TEXT DEFAULT 1.50, empty TEXT DEFAULT '', space TEXT DEFAULT ' a ', call TEXT DEFAULT 'now()', "null" TEXT DEFAULT 'null', own TEXT DEFAULT 'it''s: é; "x"', start TEXT DEFAULT '''x''',
					comma TEXT DEFAULT 'a,b', back TEXT DEFAULT 'a\b', gorm VARCHAR(1,2) DEFAULT 'a;b', expr TEXT DEFAULT (lower('A')), none TEXT DEFAULT NULL, at DATETIME DEFAULT CURRENT_TIMESTAMP`, "odd frac comma back expr at")
			case "postgres":
				checkDefaults[gmdPostgres](ctx, t, b.db, `id BIGSERIAL PRIMARY KEY, n INT DEFAULT -7, q BIGINT DEFAULT '5', f DOUBLE PRECISION DEFAULT -1.5, dec NUMERIC(10,2) DEFAULT 0.50, neg NUMERIC DEFAULT -1.5, yes BOOLEAN NOT NULL DEFAULT 't', no BOOLEAN NOT NULL DEFAULT FALSE,
					word VARCHAR(20) NOT NULL DEFAULT 'draft', num TEXT DEFAULT 12, fixed CHAR(3) DEFAULT 'ab', cut TEXT DEFAULT 'abc'::varchar(2), empty TEXT DEFAULT '', space TEXT DEFAULT ' a ', call TEXT DEFAULT 'now()', "null" TEXT DEFAULT 'null', own TEXT DEFAULT 'it''s: é; "x"',
					"cast" TEXT DEFAULT 'a::b', comma TEXT DEFAULT 'a,b', back TEXT DEFAULT 'a\b', uuid UUID DEFAULT '00000000-0000-0000-0000-000000000001', doc JSONB DEFAULT '{}', list TEXT[] DEFAULT '{}', took INTERVAL DEFAULT '1 day',
					expr TEXT DEFAULT lower('A'), "real" DOUBLE PRECISION DEFAULT 0.1::real, whole DOUBLE PRECISION DEFAULT 1.7::int, none TEXT DEFAULT NULL, at TIMESTAMPTZ DEFAULT now(), blob BYTEA DEFAULT '\x01'`, "cut comma back expr real whole at blob")
			case "mysql":
				checkDefaults[gmdMySQL](ctx, t, b.db, "id BIGINT NOT NULL DEFAULT 0 PRIMARY KEY, n INT DEFAULT -7, f DOUBLE DEFAULT 1.5, big BIGINT UNSIGNED DEFAULT 18446744073709551615, `dec` DECIMAL(10,2) DEFAULT 0.5, yes BOOLEAN NOT NULL DEFAULT TRUE, no BIT(1) NOT NULL DEFAULT 0, `bit` BIT(1) DEFAULT b'1', `real` FLOAT DEFAULT 0.1, "+
					"word VARCHAR(20) NOT NULL DEFAULT 'draft', num VARCHAR(255) DEFAULT 12, kind ENUM('a','b') DEFAULT 'b', `empty` VARCHAR(255) DEFAULT '', space VARCHAR(255) DEFAULT ' a ', `call` VARCHAR(255) DEFAULT 'uuid()', `null` VARCHAR(255) DEFAULT 'null', own VARCHAR(255) DEFAULT 'it''s: é; \"x\"', `both` VARCHAR(255) DEFAULT '''a'' = ''b''', "+
					"comma VARCHAR(255) DEFAULT 'a,b', back VARCHAR(255) DEFAULT _utf8mb4 0x615C62, time TIME DEFAULT '10:20:30', year YEAR DEFAULT 2024, expr VARCHAR(255) DEFAULT (lower('A')), `sum` VARCHAR(255) DEFAULT (1 + 2), equal VARCHAR(255) DEFAULT ('a' = 'b'), none VARCHAR(255) DEFAULT NULL, `blob` LONGBLOB DEFAULT (UNHEX('01'))", "comma back expr sum equal blob")
			case "mssql":
				checkDefaults[gmdMSSQL](ctx, t, b.db, `id BIGINT IDENTITY PRIMARY KEY, n INT DEFAULT -7, q BIGINT DEFAULT '5', f FLOAT DEFAULT 1.5, dec DECIMAL(10,2) DEFAULT 0.50, cash MONEY DEFAULT 1.5, yes BIT NOT NULL DEFAULT 1, no BIT NOT NULL DEFAULT 0,
					word VARCHAR(20) NOT NULL DEFAULT 'draft', num NVARCHAR(255) DEFAULT 12, empty NVARCHAR(255) DEFAULT '', space NVARCHAR(255) DEFAULT ' a ', call NVARCHAR(255) DEFAULT 'newid()', [null] NVARCHAR(255) DEFAULT 'null', own NVARCHAR(255) DEFAULT N'it''s: é; "x"',
					wide NVARCHAR(255) DEFAULT N' é ', page NVARCHAR(255) DEFAULT 'é', comma NVARCHAR(255) DEFAULT 'a,b', back NVARCHAR(255) DEFAULT 'a\b', expr NVARCHAR(255) DEFAULT lower('A'), none NVARCHAR(255) DEFAULT NULL, at DATETIMEOFFSET DEFAULT sysdatetimeoffset(), blob VARBINARY(MAX) DEFAULT 0x01`, "cash wide page comma back expr at blob")
			}
		})
	}
}

var leftOut = regexp.MustCompile(`(?m)^//   - (\w+): `)

func checkDefaults[T any](ctx context.Context, t *testing.T, db *liteorm.DB, columns, noted string) {
	dropTables(t, db, "gmd_rows", "gmd_new")
	t.Cleanup(func() { dropTables(t, db, "gmd_rows", "gmd_new") })
	mustExec(t, db, "CREATE TABLE gmd_rows ("+columns+")")
	models, err := gen.FromDB(ctx, db, "gmd_rows")
	if err != nil {
		t.Fatal(err)
	}
	var src bytes.Buffer
	if err := gen.WriteModels(&src, "models", models...); err != nil {
		t.Fatal(err)
	}
	typ := reflect.TypeFor[T]()
	lines := map[string]string{}
	for line := range strings.Lines(src.String()) {
		if name, _, ok := strings.Cut(strings.TrimSpace(line), " "); ok && strings.Contains(line, "`") {
			lines[name] = strings.Join(strings.Fields(line), " ")
		}
	}
	if len(lines) != typ.NumField() {
		t.Errorf("the model has %d fields, want %d", len(lines), typ.NumField())
	}
	for f := range typ.Fields() {
		want := strings.Join(strings.Fields(fmt.Sprintf("%s %s `%s`", f.Name, strings.Replace(f.Type.String(), "[]uint8", "[]byte", 1), f.Tag)), " ")
		if lines[f.Name] != want {
			t.Errorf("the model has the field\n%s, want\n%s", lines[f.Name], want)
		}
	}
	var left []string
	for _, m := range leftOut.FindAllStringSubmatch(src.String(), -1) {
		left = append(left, m[1])
	}
	if got := strings.Join(left, " "); got != noted {
		t.Errorf("the comment names the defaults of %q, want %q:\n%s", got, noted, src.String())
	}

	if err := orm.AutoMigrate[T](ctx, db); err != nil {
		t.Fatal(err)
	}
	insert := " DEFAULT VALUES"
	if db.Dialect().Features().Has(dialect.FeatOnDuplicateKey) {
		insert = " () VALUES ()"
	}
	rows := map[string]T{}
	for _, table := range []string{"gmd_rows", "gmd_new"} {
		mustExec(t, db, "INSERT INTO "+table+insert)
		got, err := query.Select[T](db).From(table).All(ctx)
		if err != nil || len(got) != 1 {
			t.Fatalf("%s: %d rows, %v", table, len(got), err)
		}
		rows[table] = got[0]
	}
	a, c := reflect.ValueOf(rows["gmd_rows"]), reflect.ValueOf(rows["gmd_new"])
	for i := range typ.NumField() {
		f := typ.Field(i)
		name := strings.ToLower(f.Name)
		had, has := reflect.Indirect(a.Field(i)), reflect.Indirect(c.Field(i))
		switch skipped := strings.Contains(" "+noted+" ", " "+name+" "); {
		case skipped && (a.Field(i).IsZero() || !c.Field(i).IsZero()):
			t.Errorf("%s has the default %v, and %v in a new table, want some and none", name, had, has)
		case !skipped && fmt.Sprint(had) != fmt.Sprint(has):
			t.Errorf("%s has the default %v, and %v in a new table", name, had, has)
		case !skipped && a.Field(i).IsZero() && name != "none" && f.Type.Kind() == reflect.Pointer:
			t.Errorf("%s has no default", name)
		}
	}

	// A zero value is stored as it is.
	v := reflect.New(typ).Elem()
	for i := range typ.NumField() {
		if p := v.Field(i); p.Kind() == reflect.Pointer && p.Type().Elem().Kind() != reflect.Struct && typ.Field(i).Type.Elem().Kind() != reflect.String {
			p.Set(reflect.New(p.Type().Elem()))
		}
	}
	v.Field(0).SetInt(2)
	row := v.Interface().(T)
	if err := orm.NewRepo[T](db).Create(ctx, &row); err != nil {
		t.Fatal(err)
	}
	got, err := orm.NewRepo[T](db).Get(ctx, reflect.ValueOf(row).Field(0).Interface())
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < typ.NumField(); i++ {
		if g := reflect.Indirect(reflect.ValueOf(got).Field(i)); g.IsValid() && !g.IsZero() {
			t.Errorf("a zero %s is stored as %v", typ.Field(i).Name, g)
		}
	}
}
