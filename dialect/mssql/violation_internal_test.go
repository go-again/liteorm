package mssql

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	mssqldriver "github.com/microsoft/go-mssqldb"

	liteorm "liteorm.org"
)

func TestViolationOf(t *testing.T) {
	for _, c := range []struct {
		number int32
		msg    string
		want   liteorm.Violation
	}{
		{2627, "Violation of PRIMARY KEY constraint 'PK_users'. Cannot insert duplicate key in object 'dbo.users'. The duplicate key value is (1).", liteorm.Violation{Table: "users", Constraint: "PK_users"}},
		{2627, "Violation of UNIQUE KEY constraint 'it's'. Cannot insert duplicate key in object 'dbo.a.b'. The duplicate key value is ('. Cannot insert duplicate key in object 'dbo.x'. The duplicate key value is (1).", liteorm.Violation{Constraint: "it's"}},
		{2627, "Violation of PRIMARY KEY constraint 'PK__#A0C'. Cannot insert duplicate key in object 'dbo.@users'. The duplicate key value is (1).", liteorm.Violation{Constraint: "PK__#A0C"}},
		{2627, `Verletzung der PRIMARY KEY-Einschränkung "PK_users". Ein doppelter Schlüssel kann in das dbo.users-Objekt nicht eingefügt werden. Der doppelte Schlüsselwert ist (1).`, liteorm.Violation{}},
		{2601, "Cannot insert duplicate key row in object 'dbo.users' with unique index 'users email'. The duplicate key value is (x' with unique index 'y'. The duplicate key value is (z).", liteorm.Violation{Table: "users", Constraint: "users email"}},
		{2601, "一意インデックス 'ux' を含むオブジェクト 'dbo.users' には重複するキー行を挿入できません。重複するキーの値は (x) です。", liteorm.Violation{}},
		{1505, "The CREATE UNIQUE INDEX statement terminated because a duplicate key was found for the object name 'dbo.users' and the index name 'ux'. The duplicate key value is (1).", liteorm.Violation{Table: "users", Constraint: "ux"}},
		{515, "Cannot insert the value NULL into column 'e, mail', table 'app.dbo.users'; column does not allow nulls. INSERT fails.", liteorm.Violation{Table: "users", Columns: []string{"e, mail"}}},
		{515, "Cannot insert the value NULL into column 'id', table 'tempdb.dbo.#t____01'; column does not allow nulls. INSERT fails.", liteorm.Violation{Columns: []string{"id"}}},
		{515, "Impossible d'insérer la valeur NULL dans la colonne 'id', table 'app.dbo.users'. Cette colonne n'accepte pas les valeurs NULL. Échec de INSERT.", liteorm.Violation{}},
		{547, `The INSERT statement conflicted with the CHECK constraint "positive". The conflict occurred in database "app", table "dbo.items", column 'quantity'.`, liteorm.Violation{Table: "items", Constraint: "positive", Columns: []string{"quantity"}}},
		{547, `The UPDATE statement conflicted with the CHECK constraint "a "b"". The conflict occurred in database "app", table "dbo.items".`, liteorm.Violation{Table: "items", Constraint: `a "b"`}},
		// The table and the column are those the row should refer to.
		{547, `The INSERT statement conflicted with the FOREIGN KEY constraint "fk". The conflict occurred in database "app", table "dbo.users", column 'id'.`, liteorm.Violation{Constraint: "fk"}},
		{547, `The INSERT statement conflicted with the FOREIGN KEY SAME TABLE constraint "fk". The conflict occurred in database "app", table "dbo.nodes", column 'id'.`, liteorm.Violation{Table: "nodes", Constraint: "fk"}},
		{547, `The DELETE statement conflicted with the REFERENCE constraint "fk". The conflict occurred in database "app", table "dbo.posts", column 'author_id'.`, liteorm.Violation{Table: "posts", Constraint: "fk", Columns: []string{"author_id"}}},
		{547, `The DELETE statement conflicted with the SAME TABLE REFERENCE constraint "fk". The conflict occurred in database "app", table "dbo.nodes".`, liteorm.Violation{Table: "nodes", Constraint: "fk"}},
		{547, `The INSERT statement conflicted with the RULE constraint "r". The conflict occurred in database "app", table "dbo.nodes".`, liteorm.Violation{}},
		{547, `Die INSERT-Anweisung steht in Konflikt mit der CHECK-Einschränkung "ck". Der Konflikt trat in der app-Datenbank, Tabelle "dbo.c", column 'n' auf.`, liteorm.Violation{}},
		{547, `The INSERT statement conflicted with the CHECK constraint "c"`, liteorm.Violation{}},
	} {
		if got := violationOf(c.number, c.msg); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%d %s: %+v, want %+v", c.number, c.msg, got, c.want)
		}
		me := mssqldriver.Error{Number: c.number, Message: c.msg}
		err := normalizeError(me)
		if got, ok := liteorm.ViolationOf(err); !ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%d %s: ViolationOf gives %+v, %v", c.number, c.msg, got, ok)
		}
		if back, ok := errors.AsType[mssqldriver.Error](err); !ok || back.Message != c.msg || !strings.HasSuffix(err.Error(), ": "+me.Error()) {
			t.Errorf("%v: the driver's error is out of reach", err)
		}
	}
}

// FuzzViolationOf: the names of a message are read as they are, or left out, whatever the
// value after them.
func FuzzViolationOf(f *testing.F) {
	f.Add("x", "users", "email", "id")
	f.Add("x' with unique index 'y'. The duplicate key value is (", "a.b", "it's", `a"b`)
	f.Add(`". The conflict occurred in database "`, "#t", "@t", "")
	f.Fuzz(func(t *testing.T, value, table, name, column string) {
		for _, s := range []string{table, name, column} {
			for _, sep := range []string{"'. ", `". `, "', ", `", `, "'; ", "' with ", "' and ", `".`, "'."} {
				if strings.Contains(s+"'", sep) || strings.Contains(s+`"`, sep) || strings.Contains(s, sep) {
					t.Skip() // nothing tells such a name from the text around it
				}
			}
		}
		check := func(number int32, msg string, want liteorm.Violation) {
			t.Helper()
			got := violationOf(number, msg)
			if got.Table != "" && got.Table != want.Table || got.Constraint != "" && got.Constraint != want.Constraint ||
				got.Columns != nil && !slices.Equal(got.Columns, want.Columns) {
				t.Errorf("%d %q: %+v, want %+v or less", number, msg, got, want)
			}
		}
		full := liteorm.Violation{Table: table, Constraint: name, Columns: []string{column}}
		check(2627, "Violation of UNIQUE KEY constraint '"+name+"'. Cannot insert duplicate key in object 'dbo."+table+"'. The duplicate key value is ("+value+").", full)
		check(2601, "Cannot insert duplicate key row in object 'dbo."+table+"' with unique index '"+name+"'. The duplicate key value is ("+value+").", full)
		check(1505, "The CREATE UNIQUE INDEX statement terminated because a duplicate key was found for the object name 'dbo."+table+"' and the index name '"+name+"'. The duplicate key value is ("+value+").", full)
		check(515, "Cannot insert the value NULL into column '"+column+"', table 'app.dbo."+table+"'; column does not allow nulls. INSERT fails.", full)
		check(547, `The DELETE statement conflicted with the REFERENCE constraint "`+name+`". The conflict occurred in database "app", table "dbo.`+table+`", column '`+column+`'.`, full)
		check(547, `The INSERT statement conflicted with the CHECK constraint "`+name+`". The conflict occurred in database "app", table "dbo.`+table+`".`, full)
		for _, n := range []int32{2627, 2601, 1505, 515, 547} {
			violationOf(n, value)
		}
	})
}
