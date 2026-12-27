package conformance_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"liteorm.org/conformance"
	"liteorm.org/migrate"
	"liteorm.org/orm"
	"liteorm.org/query"
)

const defaultsTable = "column_defaults"

type portableDefaults struct {
	ID        int64     `orm:"id,pk,noauto"`
	Active    bool      `orm:"active,notnull,default:'1'"`
	Hidden    bool      `orm:"hidden,notnull,default:'0'"`
	CreatedAt time.Time `orm:"created_at,notnull,default:(CURRENT_TIMESTAMP)"`
}

func (portableDefaults) TableName() string { return defaultsTable }

type bareTimestampDefault struct {
	ID        int64     `orm:"id,pk,noauto"`
	CreatedAt time.Time `orm:"created_at,default:CURRENT_TIMESTAMP"`
}

func (bareTimestampDefault) TableName() string { return defaultsTable }

// TestColumnDefaultSpellings: a boolean default, quoted or not, and a parenthesized
// CURRENT_TIMESTAMP work on every backend; a bare one reaches the server as written, and
// MySQL refuses it.
func TestColumnDefaultSpellings(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, defaultsTable)
			t.Cleanup(func() { dropTables(t, b.db, defaultsTable) })
			if err := orm.AutoMigrate[portableDefaults](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			mustExec(t, b.db, "INSERT INTO "+defaultsTable+" (id) VALUES (1)")
			got, err := orm.NewRepo[portableDefaults](b.db).First(ctx)
			if err != nil || !got.Active || got.Hidden || got.CreatedAt.IsZero() {
				t.Errorf("defaults = %+v, %v; want active, not hidden, and a creation time", got, err)
			}
			dropTables(t, b.db, defaultsTable)
			err = orm.AutoMigrate[bareTimestampDefault](ctx, b.db)
			if refused := b.id == conformance.BackendMySQL; (err != nil) != refused {
				t.Errorf("default:CURRENT_TIMESTAMP = %v; want refused = %v", err, refused)
			}
		})
	}
}

type beforeDefault struct {
	ID int64 `orm:"id,pk,noauto"`
}

func (beforeDefault) TableName() string { return defaultsTable }

type addedDefault struct {
	ID     int64   `orm:"id,pk,noauto"`
	Active bool    `orm:"active,default:'1'"`
	Role   string  `orm:"role,default:member,size:50"`
	Weight *int64  `orm:"weight,default:7"`
	Note   *string `orm:"note"`
}

func (addedDefault) TableName() string { return defaultsTable }

// TestAddedColumnFillsDefault: a column added with a default holds it in the rows that
// exist, so that a plain field reads them, by AutoMigrate and by a generated migration.
func TestAddedColumnFillsDefault(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		for how, add := range map[string]func() error{
			"AutoMigrate": func() error { return orm.AutoMigrate[addedDefault](ctx, b.db) },
			"GenerateMigration": func() error {
				up, _, err := orm.GenerateMigration[addedDefault](ctx, b.db)
				if err != nil {
					return err
				}
				_, err = migrate.New(b.db, migrate.WithLedgerTable("column_defaults_versions")).Up(ctx, []migrate.Migration{{Version: 1, Name: "add", Up: up}})
				return err
			},
		} {
			t.Run(string(b.id)+"/"+how, func(t *testing.T) {
				dropTables(t, b.db, defaultsTable, "column_defaults_versions")
				t.Cleanup(func() { dropTables(t, b.db, defaultsTable, "column_defaults_versions") })
				if err := orm.AutoMigrate[beforeDefault](ctx, b.db); err != nil {
					t.Fatal(err)
				}
				mustExec(t, b.db, "INSERT INTO "+defaultsTable+" (id) VALUES (1)")
				if err := add(); err != nil {
					t.Fatal(err)
				}
				got, err := orm.NewRepo[addedDefault](b.db).First(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if !got.Active || got.Role != "member" || got.Weight == nil || *got.Weight != 7 || got.Note != nil {
					t.Errorf("the row from before = %+v; want the defaults, and no note", got)
				}
			})
		}
	}
}

type defaultFlag bool

// ormBools and gormBools have every spelling of true and false as a default, in fields of
// every type that holds a truth value.
type ormBools struct {
	ID   int64          `orm:"id,pk,noauto"`
	Yes0 bool           `orm:"yes_0,default:true"`
	Yes1 *bool          `orm:"yes_1,default:TRUE"`
	Yes2 defaultFlag    `orm:"yes_2,default:True"`
	Yes3 sql.NullBool   `orm:"yes_3,default:1"`
	Yes4 sql.Null[bool] `orm:"yes_4,default:'1'"`
	Yes5 bool           `orm:"yes_5,default:'true'"`
	Yes6 *bool          `orm:"yes_6,default:'TRUE'"`
	Yes7 defaultFlag    `orm:"yes_7,default:'t'"`
	Yes8 sql.NullBool   `orm:"yes_8,default:'T'"`
	Yes9 sql.Null[bool] `orm:"yes_9,default:t"`
	No0  bool           `orm:"no_0,default:false"`
	No1  *bool          `orm:"no_1,default:FALSE"`
	No2  defaultFlag    `orm:"no_2,default:False"`
	No3  sql.NullBool   `orm:"no_3,default:0"`
	No4  sql.Null[bool] `orm:"no_4,default:'0'"`
	No5  bool           `orm:"no_5,default:'false'"`
	No6  *bool          `orm:"no_6,default:'FALSE'"`
	No7  defaultFlag    `orm:"no_7,default:'f'"`
	No8  sql.NullBool   `orm:"no_8,default:'F'"`
	No9  sql.Null[bool] `orm:"no_9,default:f"`
}

func (ormBools) TableName() string { return defaultsTable }

type gormBools struct {
	ID   int64          `gorm:"primaryKey;autoIncrement:false"`
	Yes0 defaultFlag    `gorm:"column:yes_0;default:true"`
	Yes1 sql.NullBool   `gorm:"column:yes_1;default:TRUE"`
	Yes2 sql.Null[bool] `gorm:"column:yes_2;default:True"`
	Yes3 bool           `gorm:"column:yes_3;default:1"`
	Yes4 *bool          `gorm:"column:yes_4;default:'1'"`
	Yes5 defaultFlag    `gorm:"column:yes_5;default:'true'"`
	Yes6 sql.NullBool   `gorm:"column:yes_6;default:'TRUE'"`
	Yes7 sql.Null[bool] `gorm:"column:yes_7;default:'t'"`
	Yes8 bool           `gorm:"column:yes_8;default:'T'"`
	Yes9 *bool          `gorm:"column:yes_9;default:t"`
	No0  defaultFlag    `gorm:"column:no_0;default:false"`
	No1  sql.NullBool   `gorm:"column:no_1;default:FALSE"`
	No2  sql.Null[bool] `gorm:"column:no_2;default:False"`
	No3  bool           `gorm:"column:no_3;default:0"`
	No4  *bool          `gorm:"column:no_4;default:'0'"`
	No5  defaultFlag    `gorm:"column:no_5;default:'false'"`
	No6  sql.NullBool   `gorm:"column:no_6;default:'FALSE'"`
	No7  sql.Null[bool] `gorm:"column:no_7;default:'f'"`
	No8  bool           `gorm:"column:no_8;default:'F'"`
	No9  *bool          `gorm:"column:no_9;default:f"`
}

func (gormBools) TableName() string { return defaultsTable }

// TestBoolDefaults: every spelling of true and false is the default of a boolean column, and
// stored as the truth value, by every way to make the column and on every backend.
func TestBoolDefaults(t *testing.T) {
	t.Run("orm", testBoolDefaults[ormBools])
	t.Run("gorm", testBoolDefaults[gormBools])
}

func testBoolDefaults[T any](t *testing.T) {
	ctx := context.Background()
	const ledger = "column_defaults_versions"
	for _, b := range liveBackends(t) {
		script := func() error {
			up, _, err := orm.GenerateMigration[T](ctx, b.db)
			if err != nil {
				return err
			}
			_, err = migrate.New(b.db, migrate.WithLedgerTable(ledger)).Up(ctx, []migrate.Migration{{Version: 1, Name: "add", Up: up}})
			return err
		}
		auto := func() error { return orm.AutoMigrate[T](ctx, b.db) }
		for how, steps := range map[string][]func() error{
			"new table": {auto, auto},
			"added":     {func() error { return orm.AutoMigrate[beforeDefault](ctx, b.db) }, auto},
			"script":    {func() error { return orm.AutoMigrate[beforeDefault](ctx, b.db) }, script},
		} {
			t.Run(string(b.id)+"/"+how, func(t *testing.T) {
				dropTables(t, b.db, defaultsTable, ledger)
				t.Cleanup(func() { dropTables(t, b.db, defaultsTable, ledger) })
				for i, step := range steps {
					if err := step(); err != nil {
						t.Fatal(err)
					}
					if i == 0 {
						mustExec(t, b.db, "INSERT INTO "+defaultsTable+" (id) VALUES (1)")
					}
				}
				mustExec(t, b.db, "INSERT INTO "+defaultsTable+" (id) VALUES (2)")
				for i := range 10 {
					for col, want := range map[string]bool{fmt.Sprint("yes_", i): true, fmt.Sprint("no_", i): false} {
						// In SQL, as a field would read the text 'true' too.
						n, err := query.Select[T](b.db).Filter(query.Col[bool](col).Eq(want)).Count(ctx)
						if err != nil || n != 2 {
							t.Errorf("%s: %d of 2 rows hold %v, %v", col, n, want, err)
						}
					}
				}
				if rows, err := orm.NewRepo[T](b.db).Find(ctx); err != nil || len(rows) != 2 {
					t.Errorf("read %d rows, %v", len(rows), err)
				}
			})
		}
	}
}
