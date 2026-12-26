package mysql

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	driver "github.com/go-sql-driver/mysql"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqlgen"
)

func TestViolationOf(t *testing.T) {
	const fk = "Cannot add or update a child row: a foreign key constraint fails ("
	for _, c := range []struct {
		number  uint16
		msg     string
		mysql   liteorm.Violation
		mariaDB *liteorm.Violation // nil: the same
	}{
		{1062, "Duplicate entry 'ada@example.com' for key 'users.email'", liteorm.Violation{Table: "users", Constraint: "email"}, &liteorm.Violation{}},
		{1062, "Duplicate entry '1' for key 'PRIMARY'", liteorm.Violation{Constraint: "PRIMARY"}, nil},
		{1062, "Duplicate entry 'x' for key 'y'' for key 'users.email'", liteorm.Violation{Table: "users", Constraint: "email"}, &liteorm.Violation{}},
		{1062, "Duplicate entry 'x' for key 'a.b'' for key 'it's'", liteorm.Violation{Constraint: "it's"}, nil},
		{1062, "Duplicate entry 'x' for key 'app.users.email'", liteorm.Violation{}, nil},
		{1062, "Duplicate entry 'x' for key '#sql-1_2.email'", liteorm.Violation{Constraint: "email"}, &liteorm.Violation{}},
		{1062, "Duplicate entry '' for key '*UNKNOWN*'", liteorm.Violation{}, nil},
		{1062, "Duplicate entry 'x' for key ''", liteorm.Violation{}, nil},
		{1062, "Doppelter Eintrag 'x' für Schlüssel 'email'", liteorm.Violation{}, nil},
		{1048, "Column 'it's' cannot be null", liteorm.Violation{Columns: []string{"it's"}}, nil},
		{1048, "Feld 'x' darf nicht NULL sein", liteorm.Violation{}, nil},
		{1364, "Field 'first name' doesn't have a default value", liteorm.Violation{Columns: []string{"first name"}}, nil},
		{3819, "Check constraint 'a.b' is violated.", liteorm.Violation{Constraint: "a.b"}, nil},
		{4025, "CONSTRAINT `positive` failed for `app`.`items`", liteorm.Violation{Table: "items", Constraint: "positive"}, nil},
		{4025, "CONSTRAINT `items.quantity` failed for `app`.`items`", liteorm.Violation{Table: "items", Columns: []string{"quantity"}}, nil},
		{4025, "CONSTRAINT `positive` failed for `app`", liteorm.Violation{}, nil},
		{1452, fk + "`app`.`posts`, CONSTRAINT `fk_author` FOREIGN KEY (`author_id`) REFERENCES `users` (`id`))", liteorm.Violation{Table: "posts", Constraint: "fk_author", Columns: []string{"author_id"}}, nil},
		{1451, "Cannot delete or update a parent row: a foreign key constraint fails (`app`.`a``.b`, CONSTRAINT `f``` FOREIGN KEY (`a, b`, `c`) REFERENCES `other`.`users` (`x`, `y`) ON DELETE CASCADE)", liteorm.Violation{Table: "a`.b", Constraint: "f`", Columns: []string{"a, b", "c"}}, nil},
		{1452, fk + "`app`.`#sql-alter-1-1153`, CONSTRAINT `fk` FOREIGN KEY (`id`) REFERENCES `users` (`id`))", liteorm.Violation{Constraint: "fk", Columns: []string{"id"}}, nil},
		{1452, fk + "`app`.`posts`, CONSTRAINT `fk_author` FOREIGN KEY (`auth", liteorm.Violation{}, nil},
		{1451, "Cannot delete or update a parent row: a foreign key constraint fails", liteorm.Violation{}, nil},
	} {
		if c.mariaDB == nil {
			c.mariaDB = &c.mysql
		}
		if got := violationOf(c.number, c.msg, true); !reflect.DeepEqual(got, c.mysql) {
			t.Errorf("%d %s: %+v, want %+v", c.number, c.msg, got, c.mysql)
		}
		if got := violationOf(c.number, c.msg, false); !reflect.DeepEqual(got, *c.mariaDB) {
			t.Errorf("%d %s: %+v from a server that names the key alone, want %+v", c.number, c.msg, got, *c.mariaDB)
		}
	}
}

// TestNormalizer: the names of a constraint come with the same text and chain.
func TestNormalizer(t *testing.T) {
	my := &driver.MySQLError{Number: 1062, Message: "Duplicate entry 'x' for key 'users.email'"}
	err := normalizer(sqlgen.MySQL)(my)
	want := liteorm.Violation{Table: "users", Constraint: "email"}
	if got, ok := liteorm.ViolationOf(err); !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, %v; want %+v", got, ok, want)
	}
	if err.Error() != normalizeError(my).Error() || !errors.Is(err, liteorm.ErrUnique) {
		t.Errorf("%v is not the error of a unique key", err)
	}
	if back, ok := errors.AsType[*driver.MySQLError](err); !ok || back != my {
		t.Error("the driver's error is out of reach")
	}
	if got, ok := liteorm.ViolationOf(normalizer(sqlgen.MySQLWithoutFunctionalIndexes)(my)); !ok || !reflect.DeepEqual(got, liteorm.Violation{}) {
		t.Errorf("a key with a dot on MariaDB: %+v, %v", got, ok)
	}
	other := errors.New("boom")
	if got := normalizer(sqlgen.MySQL)(other); got != other {
		t.Errorf("another error became %v", got)
	}
	if err := normalizer(sqlgen.MySQL)(nil); err != nil {
		t.Errorf("nil became %v", err)
	}
}

// FuzzViolationOf: the names of a message are read as they are, or left out, whatever the
// value before them.
func FuzzViolationOf(f *testing.F) {
	f.Add("x", "users", "email", "id")
	f.Add("x' for key 'y", "a.b", "it's", "a`, `b")
	f.Add("", "#sql-1", "items.n", "`")
	f.Fuzz(func(t *testing.T, value, table, name, column string) {
		if strings.Contains(table+"."+name, "' for key '") {
			t.Skip() // nothing tells such a name from a value
		}
		quote := func(s string) string { return "`" + strings.ReplaceAll(s, "`", "``") + "`" }
		check := func(number uint16, msg string, tableAndKey bool, want liteorm.Violation) {
			t.Helper()
			got := violationOf(number, msg, tableAndKey)
			if got.Table != "" && got.Table != want.Table || got.Constraint != "" && got.Constraint != want.Constraint ||
				got.Columns != nil && !slices.Equal(got.Columns, want.Columns) {
				t.Errorf("%d %q: %+v, want %+v or less", number, msg, got, want)
			}
		}
		full := liteorm.Violation{Table: table, Constraint: name, Columns: []string{column}}
		check(1062, "Duplicate entry '"+value+"' for key '"+table+"."+name+"'", true, full)
		check(1062, "Duplicate entry '"+value+"' for key '"+name+"'", false, full)
		check(1048, "Column '"+column+"' cannot be null", true, full)
		check(3819, "Check constraint '"+name+"' is violated.", true, full)
		if own, ok := strings.CutPrefix(name, table+"."); ok {
			check(4025, "CONSTRAINT "+quote(name)+" failed for "+quote(value)+"."+quote(table), false, liteorm.Violation{Table: table, Columns: []string{own}})
		} else {
			check(4025, "CONSTRAINT "+quote(name)+" failed for "+quote(value)+"."+quote(table), false, full)
		}
		full.Columns = []string{column, value}
		msg := " a foreign key constraint fails (" + quote(value) + "." + quote(table) + ", CONSTRAINT " + quote(name) + " FOREIGN KEY (" + quote(column) + ", " + quote(value) + ") REFERENCES `x` (`y`))"
		check(1452, msg, true, full)
		if got := violationOf(1452, msg, true); got.Constraint != name || !slices.Equal(got.Columns, full.Columns) {
			t.Errorf("%q: %+v, want %+v", msg, got, full)
		}
		for _, n := range []uint16{1062, 1452, 4025} {
			violationOf(n, value, true)
		}
	})
}
