package conformance_test

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// The live tables have columns whose definitions hold more than a type, and the models
// give each column another type.

type rtMySQL struct {
	ID      int64     `orm:"id,pk"`
	Name    string    `orm:"name,type:LONGTEXT"`
	Quoted  string    `orm:"quoted,type:VARCHAR(80)"`
	At      time.Time `orm:"at"`
	Whole   time.Time `orm:"whole,type:DATETIME"`
	Flag    int64     `orm:"flag"`
	Price   float64   `orm:"price"`
	Twice   int64     `orm:"twice"`
	Kept    int64     `orm:"kept"`
	Token   string    `orm:"token,type:CHAR(36)"`
	Hidden  int64     `orm:"hidden"`
	Plain   *int64    `orm:"plain"`
	Text    string    `orm:"text_col,type:VARCHAR(50)"`
	ToInt   int64     `orm:"to_int"`
	Collate string    `orm:"own,type:VARCHAR(20) CHARACTER SET ascii COLLATE ascii_bin"`
}

func (rtMySQL) TableName() string { return "rt_items" }

const rtMySQLTable = "CREATE TABLE rt_items (" +
	"id INT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT 'the key', " +
	"name VARCHAR(40) CHARACTER SET latin1 COLLATE latin1_bin NOT NULL DEFAULT 'it''s, (one' COMMENT 'a \\\\ b\\n, `name` DEFAULT ''c'' (d', " +
	"quoted TEXT COLLATE utf8mb4_bin NOT NULL, " +
	"at TIMESTAMP(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3), " +
	"whole TIMESTAMP(2) NULL DEFAULT CURRENT_TIMESTAMP(2), " +
	"flag TINYINT(1) NOT NULL DEFAULT 1, " +
	"price DECIMAL(10,2) NOT NULL DEFAULT 1.50, " +
	"twice INT GENERATED ALWAYS AS (flag * 2) VIRTUAL COMMENT 'computed', " +
	"kept INT GENERATED ALWAYS AS (flag * 3) STORED, " +
	"token VARCHAR(36) NOT NULL DEFAULT (UUID()), " +
	"hidden INT NOT NULL DEFAULT 7 INVISIBLE, " +
	"plain INT NULL, " +
	"text_col TEXT CHARACTER SET latin1, " +
	"to_int VARCHAR(20) CHARACTER SET latin1 COLLATE latin1_bin NOT NULL DEFAULT '5', " +
	"own TEXT CHARACTER SET latin1, " +
	"PRIMARY KEY (id))"

// rtMySQLWant is what the catalog says after the change for the columns whose default or
// character set the new type reads another way.
var rtMySQLWant = map[conformance.BackendID]map[string]string{
	conformance.BackendMySQL: {
		"name":   `2|NO|_utf8mb4\'it\\\'s, (one\'|DEFAULT_GENERATED|` + rtComment + "|latin1|latin1_bin|",
		"at":     "4|NO|CURRENT_TIMESTAMP(6)|DEFAULT_GENERATED on update CURRENT_TIMESTAMP(6)||||",
		"whole":  "5|YES|CURRENT_TIMESTAMP|DEFAULT_GENERATED||||",
		"price":  "7|NO|1.5|||||",
		"to_int": "14|NO|5|||||",
		"own":    "15|YES|none|||ascii|ascii_bin|",
	},
	conformance.BackendMariaDB: {
		"name":   `2|NO|'it\'s, (one'||` + rtComment + "|latin1|latin1_bin|",
		"at":     "4|NO|current_timestamp(6)|on update current_timestamp(6)||||",
		"whole":  "5|YES|current_timestamp()|||||",
		"price":  "7|NO|1.5|||||",
		"to_int": "14|NO|5|||||",
		"own":    "15|YES|NULL|||ascii|ascii_bin|",
	},
}

// rtComment is the comment of the column name.
const rtComment = "a \\ b\n, `name` DEFAULT 'c' (d"

type rtPostgres struct {
	ID    int64    `orm:"id,pk"`
	Name  string   `orm:"name"`
	Label string   `orm:"label,type:varchar(80)"`
	Count int64    `orm:"count"`
	Twice int64    `orm:"twice"`
	Plain *float64 `orm:"plain"`
	Ident int64    `orm:"ident"`
}

func (rtPostgres) TableName() string { return "rt_items" }

const rtPostgresTable = `CREATE TABLE rt_items (
	id SERIAL PRIMARY KEY, name VARCHAR(40) COLLATE "C" NOT NULL DEFAULT 'it''s',
	label TEXT NOT NULL, count INTEGER NOT NULL DEFAULT 4,
	twice INTEGER GENERATED ALWAYS AS (3 * 2) STORED, plain REAL,
	ident INTEGER GENERATED ALWAYS AS IDENTITY)`

type rtMSSQL struct {
	ID     int64    `orm:"id,pk"`
	Name   string   `orm:"name,size:80"`
	Named  int64    `orm:"named"`
	Unnam  int64    `orm:"unnamed"`
	Plain  *int64   `orm:"plain"`
	Sparse *int64   `orm:"sparse"`
	Needed float64  `orm:"needed"`
	Own    string   `orm:"own,type:nvarchar(20) COLLATE Latin1_General_BIN2"`
	Opt    *float64 `orm:"opt"`
}

func (rtMSSQL) TableName() string { return "rt_items" }

const rtMSSQLTable = `CREATE TABLE rt_items (
	id INT IDENTITY(5,2) NOT NULL, name VARCHAR(40) COLLATE Latin1_General_BIN NOT NULL,
	named INT NOT NULL CONSTRAINT rt_named DEFAULT 4, unnamed SMALLINT NOT NULL DEFAULT (1 + 1),
	plain INT NULL, sparse INT SPARSE NULL, needed DECIMAL(10,2) NOT NULL,
	own VARCHAR(20) COLLATE Latin1_General_BIN NOT NULL, opt REAL NULL)`

// rtCatalog are the queries for what the catalog says of each column but its type, the
// column's name first.
var rtCatalog = map[conformance.BackendID]string{
	conformance.BackendMySQL: `SELECT column_name, CONCAT_WS('|', ordinal_position, is_nullable, IFNULL(column_default, 'none'), extra, column_comment,
		IFNULL(character_set_name, ''), IFNULL(collation_name, ''), IFNULL(generation_expression, '')) FROM information_schema.columns
		WHERE table_schema = DATABASE() AND table_name = 'rt_items'`,
	conformance.BackendPostgres: `SELECT column_name, concat_ws('|', ordinal_position, is_nullable, coalesce(column_default, 'none'), collation_name,
		is_identity, identity_generation, is_generated, generation_expression) FROM information_schema.columns WHERE table_name = 'rt_items'`,
	conformance.BackendMSSQL: `SELECT c.name, CONCAT(c.column_id, '|', c.is_nullable, '|', c.is_sparse, '|', c.is_identity, '|', IDENT_SEED('rt_items'), IDENT_INCR('rt_items'), '|',
		c.collation_name, '|', dc.name, '|', dc.definition) FROM sys.columns c LEFT JOIN sys.default_constraints dc ON dc.object_id = c.default_object_id
		WHERE c.object_id = OBJECT_ID('rt_items')`,
}

func rtColumns(t *testing.T, db *liteorm.DB, id conformance.BackendID) map[string]string {
	t.Helper()
	if id == conformance.BackendMariaDB {
		id = conformance.BackendMySQL
	}
	rows, err := db.Query(context.Background(), rtCatalog[id])
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var name, def string
		if err := rows.Scan(&name, &def); err != nil {
			t.Fatal(err)
		}
		out[name] = def
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// rtStatements returns the statements a script has commented out behind a note, of which
// each line is one.
func rtStatements(t *testing.T, script string) []string {
	t.Helper()
	var out []string
	for line := range strings.SplitSeq(script, "\n") {
		if _, stmt, ok := strings.Cut(line, "ALTER TABLE"); ok && strings.HasPrefix(line, "-- ") {
			out = append(out, "ALTER TABLE"+stmt)
			continue
		}
		if !strings.HasSuffix(line, "manually") {
			t.Errorf("a line without a statement: %q", line)
		}
	}
	return out
}

func rtRun(t *testing.T, db *liteorm.DB, stmts []string) {
	t.Helper()
	for _, s := range stmts {
		if _, err := db.Exec(context.Background(), s); err != nil {
			t.Errorf("%s\n%v", s, err)
		}
	}
}

// rtCheck creates the live table, runs what GenerateMigration writes for T's columns, each
// of which has another type, and compares what the catalog says of the columns.
func rtCheck[T any](t *testing.T, b liveDB, create string, want map[string]string) (down string) {
	t.Helper()
	ctx := context.Background()
	if _, err := b.db.Exec(ctx, create); err != nil {
		t.Fatal(err)
	}
	before := rtColumns(t, b.db, b.id)
	up, down, err := orm.GenerateMigration[T](ctx, b.db)
	if err != nil {
		t.Fatal(err)
	}
	stmts := rtStatements(t, up)
	if s, err := orm.SchemaOf[T](); err != nil || len(stmts) != len(s.Fields) {
		t.Errorf("%d statements for %d columns, %v:\n%s", len(stmts), len(s.Fields), err, up)
	}
	rtRun(t, b.db, stmts)
	after := rtColumns(t, b.db, b.id)
	maps.Copy(before, want)
	for col, w := range before {
		if after[col] != w {
			t.Errorf("%s was changed\n from %s\n to   %s", col, w, after[col])
		}
	}
	if ch, err := orm.Diff[T](ctx, b.db); err != nil || len(ch.Changed) != 0 {
		t.Errorf("Diff afterward = %+v, %v; want no type change", ch.Changed, err)
	}
	return down
}

// TestRetypeColumnKeepsTheRest: the statement GenerateMigration writes for a column of
// another type changes the type and nothing else of the column.
func TestRetypeColumnKeepsTheRest(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		if b.id == conformance.BackendSQLite {
			continue // it can't change a column's type
		}
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "rt_items")
			t.Cleanup(func() { dropTables(t, b.db, "rt_items") })
			created := func() (def string) {
				var name string
				if err := b.db.QueryRow(ctx, "SHOW CREATE TABLE rt_items").Scan(&name, &def); err != nil {
					t.Fatal(err)
				}
				return def
			}
			switch b.id {
			case conformance.BackendPostgres:
				rtCheck[rtPostgres](t, b, rtPostgresTable, nil)
				if _, err := b.db.Exec(ctx, "INSERT INTO rt_items (label) VALUES ('a')"); err != nil {
					t.Error(err)
				}
			case conformance.BackendMSSQL:
				rtCheck[rtMSSQL](t, b, rtMSSQLTable, map[string]string{"own": "8|0|0|0|52|Latin1_General_BIN2||"})
				if _, err := b.db.Exec(ctx, "INSERT INTO rt_items (name, needed, own) VALUES ('a', 1, 'b')"); err != nil {
					t.Error(err)
				}
			default:
				if _, err := b.db.Exec(ctx, rtMySQLTable); err != nil {
					t.Fatal(err)
				}
				def := created()
				dropTables(t, b.db, "rt_items")
				down := rtCheck[rtMySQL](t, b, rtMySQLTable, rtMySQLWant[b.id])
				if _, err := b.db.Exec(ctx, "INSERT INTO rt_items (quoted) VALUES ('a')"); err != nil {
					t.Error(err)
				}
				var name string
				if err := b.db.QueryRow(ctx, "SELECT name FROM rt_items").Scan(&name); err != nil || name != "it's, (one" {
					t.Errorf("the default of name is %q, %v", name, err)
				}
				rtRun(t, b.db, rtStatements(t, down))
				if undone := created(); undone != strings.Replace(def, "\n) ENGINE=InnoDB ", "\n) ENGINE=InnoDB AUTO_INCREMENT=2 ", 1) {
					t.Errorf("the down script leaves\n%s\nwant\n%s", undone, def)
				}
			}
		})
	}
}

// rvItem gives each column of the live table a type that Postgres doesn't convert the old one
// to by itself.
type rvItem struct {
	ID    int64   `orm:"id,pk"`
	Flag  bool    `orm:"flag"`
	Big   bool    `orm:"big"`
	Price float64 `orm:"price"`
	Num   int64   `orm:"num"`
	Size  int64   `orm:"size"`
	Text  string  `orm:"txt"`
	Short string  `orm:"short,type:varchar(5)"`
}

func (rvItem) TableName() string { return "rv_items" }

// TestRetypeColumnConverts: the statement for a type that Postgres converts to only when told
// how says so, and the default goes along.
func TestRetypeColumnConverts(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		if b.id != conformance.BackendPostgres {
			continue
		}
		dropTables(t, b.db, "rv_items")
		t.Cleanup(func() { dropTables(t, b.db, "rv_items") })
		execAll(t, b.db, `CREATE TABLE rv_items (id BIGSERIAL PRIMARY KEY, flag INTEGER NOT NULL DEFAULT 1, big BIGINT, price TEXT DEFAULT '1.5',
			num VARCHAR(9) NOT NULL DEFAULT '7', size BOOLEAN NOT NULL DEFAULT TRUE, txt BOOLEAN DEFAULT TRUE, short TEXT)`,
			"INSERT INTO rv_items (flag, big, price, num, size, txt, short) VALUES (0, 5000000000, '2.5', '9', FALSE, FALSE, 'ab')")
		up, _, err := orm.GenerateMigration[rvItem](ctx, b.db)
		if err != nil {
			t.Fatal(err)
		}
		stmts := rtStatements(t, up)
		if len(stmts) != 7 {
			t.Errorf("%d statements for 7 columns:\n%s", len(stmts), up)
		}
		rtRun(t, b.db, stmts)
		execAll(t, b.db, "INSERT INTO rv_items (big, short) VALUES (FALSE, 'cd')")
		got, err := orm.NewRepo[rvItem](b.db).OrderBy(query.RawOrderTerm("id")).Find(ctx)
		want := []rvItem{{1, false, true, 2.5, 9, 0, "false", "ab"}, {2, true, false, 1.5, 7, 1, "true", "cd"}}
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("the rows = %+v, %v\nwant %+v", got, err, want)
		}
		execAll(t, b.db, "INSERT INTO rv_items (big, short) VALUES (NULL, '')")
	}
}
