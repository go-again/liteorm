package random_test

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	liteorm "liteorm.org"
)

// catalog is a schema as the database's own catalog describes it, read without LiteORM's
// introspection. Each table has its parts by what they are, such as "column qty" or
// "foreign key (owner_id) → owners (id)", and the rest of their definition. The names of
// indexes and constraints are left out, apart from those of triggers.
type catalog map[string]map[string]string

func (c catalog) clone() catalog {
	out := catalog{}
	for t, parts := range c {
		out[t] = maps.Clone(parts)
	}
	return out
}

func (c catalog) add(table, part, def string) {
	if c[table] == nil {
		c[table] = map[string]string{}
	}
	if had, ok := c[table][part]; ok && had != def {
		def = had + " and " + def
	}
	c[table][part] = def
}

// rename gives table another name, in the foreign keys that refer to it too.
func (c catalog) rename(from, to string) {
	if c[from] == nil {
		return
	}
	c[to] = c[from]
	delete(c, from)
	for t, parts := range c {
		out := map[string]string{}
		for p, def := range parts {
			out[strings.Replace(p, "→ "+from+" (", "→ "+to+" (", 1)] = def
		}
		c[t] = out
	}
}

// difference lists what a and b don't have in common.
func (c catalog) difference(o catalog) []string {
	var out []string
	for _, t := range slices.Sorted(maps.Keys(merged(c, o))) {
		for _, p := range slices.Sorted(maps.Keys(merged(c[t], o[t]))) {
			a, inA := c[t][p]
			b, inB := o[t][p]
			switch {
			case !inB:
				out = append(out, fmt.Sprintf("%s: only the first has %s %s", t, p, a))
			case !inA:
				out = append(out, fmt.Sprintf("%s: only the second has %s %s", t, p, b))
			case a != b:
				out = append(out, fmt.Sprintf("%s: %s is %s in the first and %s in the second", t, p, a, b))
			}
		}
	}
	return out
}

func merged[V any](a, b map[string]V) map[string]V {
	out := map[string]V{}
	maps.Copy(out, a)
	maps.Copy(out, b)
	return out
}

// sameLinks takes the order out of the primary key of a join table, which goes by the model that
// is migrated first.
func (c catalog) sameLinks(table string) {
	for p, def := range maps.Clone(c[table]) {
		if rest, ok := strings.CutPrefix(p, "primary key"); ok {
			delete(c[table], p)
			cols := strings.Split(strings.Trim(rest, " ()"), ",")
			if i := strings.Index(rest, " ("); i > 0 { // SQL Server has the kind of the index before them
				cols = strings.Split(strings.Trim(rest[i:], " ()"), ",")
			}
			for i := range cols {
				cols[i] = strings.TrimSpace(cols[i])
			}
			slices.Sort(cols)
			c.add(table, "primary key "+strings.Join(cols, ", "), def)
		} else if strings.HasPrefix(p, "column") {
			c[table][p] = strings.Replace(def, " key=2 ", " key=1 ", 1)
		}
	}
}

// texts reads the rows of a query, each value as text, and "NULL" for a NULL.
func texts(ctx context.Context, sess liteorm.Session, q string) (cols []string, rows [][]string, err error) {
	for range 50 { // as long as a connection of Postgres has a plan from before the table changed
		if cols, rows, err = readTexts(ctx, sess, q); err == nil || !strings.Contains(err.Error(), "cached plan must not change") {
			break
		}
	}
	return cols, rows, err
}

func readTexts(ctx context.Context, sess liteorm.Session, q string) ([]string, [][]string, error) {
	rows, err := sess.Query(ctx, q)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", q, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, nil, err
	}
	var out [][]string
	for rows.Next() {
		vals, dest := make([]any, len(cols)), make([]any, len(cols))
		for i := range vals {
			dest[i] = &vals[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, nil, err
		}
		r := make([]string, len(cols))
		for i, v := range vals {
			r[i] = textOf(v)
		}
		out = append(out, r)
	}
	return cols, out, rows.Err()
}

func textOf(v any) string {
	switch v := v.(type) {
	case nil:
		return "NULL"
	case []byte:
		return string(v)
	case time.Time:
		return v.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprint(v)
}

func readCatalog(ctx context.Context, sess liteorm.Session, tr *traits) (catalog, error) {
	c := catalog{}
	each := func(q string, add func(r []string)) error {
		_, rows, err := texts(ctx, sess, q)
		for _, r := range rows {
			add(r)
		}
		return err
	}
	switch tr.name {
	case "sqlite":
		return c, sqliteCatalog(ctx, sess, c)
	case "postgres":
		return c, firstError(
			func() error {
				return each(`SELECT c.relname, a.attname, format_type(a.atttypid, a.atttypmod), a.attnotnull, coalesce(pg_get_expr(d.adbin, d.adrelid), 'none'), a.attidentity::text, a.attgenerated::text, a.attcollation::regcollation::text
FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped LEFT JOIN pg_attrdef d ON d.adrelid = c.oid AND d.adnum = a.attnum
WHERE c.relnamespace = current_schema()::regnamespace AND c.relkind IN ('r', 'p')`, func(r []string) {
					c.add(r[0], "column "+r[1], fmt.Sprintf("%s notnull=%s default=%s identity=%s generated=%s collation=%s", r[2], r[3], r[4], r[5], r[6], r[7]))
				})
			},
			func() error {
				return each(`SELECT c.relname, pg_get_indexdef(i.indexrelid), i.indisprimary FROM pg_index i JOIN pg_class c ON c.oid = i.indrelid WHERE c.relnamespace = current_schema()::regnamespace`, func(r []string) {
					if _, def, ok := strings.Cut(r[1], " USING "); ok {
						c.add(r[0], kindOfIndex(r[2] == "true", strings.HasPrefix(r[1], "CREATE UNIQUE"))+" "+def, "")
					}
				})
			},
			func() error {
				return each(`SELECT c.relname, k.contype::text, pg_get_constraintdef(k.oid), coalesce(p.relname, '') FROM pg_constraint k JOIN pg_class c ON c.oid = k.conrelid LEFT JOIN pg_class p ON p.oid = k.confrelid WHERE c.relnamespace = current_schema()::regnamespace AND k.contype IN ('c', 'f')`, func(r []string) {
					addConstraint(c, r[0], r[2])
				})
			},
			func() error {
				return each(`SELECT c.relname, t.tgname, pg_get_triggerdef(t.oid) FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid WHERE NOT t.tgisinternal AND c.relnamespace = current_schema()::regnamespace`, func(r []string) {
					c.add(r[0], "trigger "+r[1], r[2])
				})
			},
			func() error {
				return each(`SELECT c.relname, pg_get_viewdef(c.oid) FROM pg_class c WHERE c.relkind = 'v' AND c.relnamespace = current_schema()::regnamespace`, func(r []string) { c.add(r[0], "view", r[1]) })
			})
	case "mysql", "mariadb":
		_, tables, err := texts(ctx, sess, "SHOW FULL TABLES")
		if err != nil {
			return nil, err
		}
		for _, t := range tables {
			if t[1] != "BASE TABLE" {
				continue
			}
			_, got, err := texts(ctx, sess, "SHOW CREATE TABLE "+string(sess.Dialect().QuoteIdent(nil, t[0])))
			if err != nil {
				return nil, err
			}
			mysqlTable(c, t[0], got[0][1])
		}
		return c, firstError(
			func() error {
				return each("SELECT event_object_table, trigger_name, action_statement FROM information_schema.triggers WHERE trigger_schema = DATABASE()", func(r []string) { c.add(r[0], "trigger "+r[1], r[2]) })
			},
			func() error {
				return each("SELECT table_name, view_definition FROM information_schema.views WHERE table_schema = DATABASE()", func(r []string) { c.add(r[0], "view", r[1]) })
			})
	}
	return c, mssqlCatalog(each, c)
}

func firstError(steps ...func() error) error {
	for _, f := range steps {
		if err := f(); err != nil {
			return err
		}
	}
	return nil
}

func kindOfIndex(primary, unique bool) string {
	switch {
	case primary:
		return "primary key"
	case unique:
		return "unique index"
	}
	return "index"
}

var foreignKeyClause = regexp.MustCompile("(?i)FOREIGN KEY \\((.*?)\\) REFERENCES (.*?) ?\\((.*?)\\)(.*)")

var unquote = strings.NewReplacer("`", "", `"`, "")

// negative is how MySQL writes a number below zero in some expressions.
var negative = regexp.MustCompile(`-\((\d+)\)`)

// addConstraint adds a CHECK or FOREIGN KEY clause.
func addConstraint(c catalog, table, def string) {
	m := foreignKeyClause.FindStringSubmatch(def)
	if m == nil {
		c.add(table, negative.ReplaceAllString(def, "-$1"), "")
		return
	}
	addForeignKey(c, table, unquote.Replace(m[1]), unquote.Replace(m[2]), unquote.Replace(m[3]), m[4])
}

func addForeignKey(c catalog, table, col, ref, refCol, actions string) {
	actions = strings.NewReplacer("ON DELETE NO ACTION", "", "ON UPDATE NO ACTION", "", "ON DELETE RESTRICT", "", "ON UPDATE RESTRICT", "").Replace(strings.ToUpper(actions))
	words := strings.Fields(actions)
	if i := slices.Index(words, "UPDATE"); i == 1 && slices.Contains(words, "DELETE") { // the catalogs differ in the order
		j := slices.Index(words, "DELETE") - 1
		words = append(slices.Clone(words[j:]), words[:j]...)
	}
	c.add(table, fmt.Sprintf("foreign key (%s) → %s (%s)", col, ref, refCol), strings.Join(words, " "))
}

var mysqlKey = regexp.MustCompile("^((?:UNIQUE |FULLTEXT |SPATIAL )?KEY) `(?:[^`]|``)*` (.*)$")

// mysqlTable reads the lines of SHOW CREATE TABLE.
func mysqlTable(c catalog, table, def string) {
	lines := strings.Split(def, "\n")
	for _, line := range lines[1 : len(lines)-1] {
		line = strings.TrimSuffix(strings.TrimSpace(line), ",")
		if line[0] == '`' {
			name, def, _ := strings.Cut(line[1:], "` ")
			c.add(table, "column "+name, def)
			continue
		}
		if rest, ok := strings.CutPrefix(line, "CONSTRAINT "); ok {
			_, rest, _ = strings.Cut(rest[1:], "` ")
			line = rest
		}
		if m := mysqlKey.FindStringSubmatch(line); m != nil {
			line = strings.ToLower(strings.Replace(m[1], "KEY", "index", 1)) + " " + m[2]
		}
		if strings.HasPrefix(line, "FOREIGN KEY") || strings.HasPrefix(line, "CHECK") {
			addConstraint(c, table, line)
			continue
		}
		if rest, ok := strings.CutPrefix(line, "PRIMARY KEY"); ok {
			line = "primary key" + rest
		}
		c.add(table, line, "")
	}
}

var checkClause = regexp.MustCompile(`(?i)\bCHECK \(`)

func sqliteCatalog(ctx context.Context, sess liteorm.Session, c catalog) error {
	_, objects, err := texts(ctx, sess, "SELECT type, name, tbl_name, sql FROM sqlite_schema WHERE name NOT LIKE 'sqlite_%'")
	if err != nil {
		return err
	}
	for _, o := range objects {
		quoted := `"` + o[1] + `"`
		switch o[0] {
		case "trigger":
			c.add(o[2], "trigger "+o[1], o[3])
		case "view":
			c.add(o[1], "view", o[3])
		case "table":
			_, cols, err := texts(ctx, sess, "PRAGMA table_xinfo("+quoted+")") // cid, name, type, notnull, dflt_value, pk, hidden
			if err != nil {
				return err
			}
			for _, r := range cols {
				c.add(o[1], "column "+r[1], fmt.Sprintf("%s notnull=%s default=%s key=%s hidden=%s", r[2], r[3], r[4], r[5], r[6]))
			}
			_, keys, err := texts(ctx, sess, "PRAGMA foreign_key_list("+quoted+")") // id, seq, table, from, to, on_update, on_delete
			if err != nil {
				return err
			}
			for _, r := range keys {
				addForeignKey(c, o[1], r[3], r[2], r[4], "ON DELETE "+r[6]+" ON UPDATE "+r[5])
			}
			for _, at := range checkClause.FindAllStringIndex(o[3], -1) {
				depth, end := 1, at[1]
				for ; depth > 0 && end < len(o[3]); end++ {
					switch o[3][end] {
					case '(':
						depth++
					case ')':
						depth--
					}
				}
				c.add(o[1], "CHECK ("+o[3][at[1]:end], "")
			}
			if strings.Contains(strings.ToUpper(o[3]), "AUTOINCREMENT") {
				c.add(o[1], "autoincrement", "")
			}
			_, indexes, err := texts(ctx, sess, "PRAGMA index_list("+quoted+")") // seq, name, unique, origin, partial
			if err != nil {
				return err
			}
			for _, x := range indexes {
				_, parts, err := texts(ctx, sess, `PRAGMA index_xinfo("`+x[1]+`")`) // seqno, cid, name, desc, coll, key
				if err != nil {
					return err
				}
				var on []string
				for _, p := range parts {
					if p[5] == "1" {
						on = append(on, p[2]+" "+p[4]+map[string]string{"1": " desc"}[p[3]])
					}
				}
				where := ""
				for _, i := range objects {
					if i[0] == "index" && i[1] == x[1] {
						if _, w, ok := strings.Cut(i[3], " WHERE "); ok {
							where = " WHERE " + w
						}
						if strings.Contains(strings.Join(on, ","), "NULL ") { // an expression
							_, where, _ = strings.Cut(i[3], " ON ")
						}
					}
				}
				c.add(o[1], kindOfIndex(x[3] == "pk", x[2] == "1")+" ("+strings.Join(on, ", ")+")"+where, "")
			}
		}
	}
	return nil
}

func mssqlCatalog(each func(q string, add func(r []string)) error, c catalog) error {
	return firstError(
		func() error {
			return each(`SELECT t.name, c.name, y.name, c.max_length, c.precision, c.scale, c.is_nullable, c.is_identity, coalesce(d.definition, 'none'), coalesce(m.definition, 'no'), coalesce(c.collation_name, '')
FROM sys.tables t JOIN sys.columns c ON c.object_id = t.object_id JOIN sys.types y ON y.user_type_id = c.user_type_id
LEFT JOIN sys.default_constraints d ON d.object_id = c.default_object_id LEFT JOIN sys.computed_columns m ON m.object_id = c.object_id AND m.column_id = c.column_id`, func(r []string) {
				c.add(r[0], "column "+r[1], fmt.Sprintf("%s(%s,%s,%s) nullable=%s identity=%s default=%s computed=%s collation=%s", r[2], r[3], r[4], r[5], r[6], r[7], r[8], r[9], r[10]))
			})
		},
		func() error {
			return each(`SELECT t.name, i.is_primary_key, i.is_unique, i.type_desc, (SELECT string_agg(cast(concat(c.name, CASE WHEN k.is_descending_key = 1 THEN ' desc' ELSE '' END, CASE WHEN k.is_included_column = 1 THEN ' included' ELSE '' END) AS nvarchar(max)), ', ') WITHIN GROUP (ORDER BY k.is_included_column, k.key_ordinal)
	FROM sys.index_columns k JOIN sys.columns c ON c.object_id = k.object_id AND c.column_id = k.column_id WHERE k.object_id = i.object_id AND k.index_id = i.index_id), coalesce(i.filter_definition, '')
FROM sys.tables t JOIN sys.indexes i ON i.object_id = t.object_id WHERE i.type > 0`, func(r []string) {
				c.add(r[0], fmt.Sprintf("%s %s (%s) %s", kindOfIndex(r[1] == "true", r[2] == "true"), r[3], r[4], r[5]), "")
			})
		},
		func() error {
			return each(`SELECT t.name, (SELECT string_agg(c.name, ', ') FROM sys.foreign_key_columns k JOIN sys.columns c ON c.object_id = k.parent_object_id AND c.column_id = k.parent_column_id WHERE k.constraint_object_id = f.object_id), object_name(f.referenced_object_id),
	(SELECT string_agg(c.name, ', ') FROM sys.foreign_key_columns k JOIN sys.columns c ON c.object_id = k.referenced_object_id AND c.column_id = k.referenced_column_id WHERE k.constraint_object_id = f.object_id), f.delete_referential_action_desc, f.update_referential_action_desc, f.is_disabled, f.is_not_trusted
FROM sys.foreign_keys f JOIN sys.tables t ON t.object_id = f.parent_object_id`, func(r []string) {
				bad := ""
				if r[6] == "true" || r[7] == "true" {
					bad = " NOT TRUSTED"
				}
				addForeignKey(c, r[0], r[1], r[2], r[3], strings.ReplaceAll("ON DELETE "+r[4]+" ON UPDATE "+r[5], "_", " ")+bad)
			})
		},
		func() error {
			return each(`SELECT t.name, k.definition FROM sys.check_constraints k JOIN sys.tables t ON t.object_id = k.parent_object_id`, func(r []string) { c.add(r[0], "CHECK "+r[1], "") })
		},
		func() error {
			return each(`SELECT t.name, g.name, m.definition FROM sys.triggers g JOIN sys.tables t ON t.object_id = g.parent_id JOIN sys.sql_modules m ON m.object_id = g.object_id`, func(r []string) { c.add(r[0], "trigger "+r[1], r[2]) })
		},
		func() error {
			return each(`SELECT v.name, m.definition FROM sys.views v JOIN sys.sql_modules m ON m.object_id = v.object_id WHERE v.is_ms_shipped = 0`, func(r []string) { c.add(r[0], "view", r[1]) })
		})
}

// snapshot is the rows of each table, by table and key, each value as the database gives it.
type snapshot map[string]map[string]map[string]string

// readRows reads every row of the tables of c, whose keys are the columns of keys.
func readRows(ctx context.Context, sess liteorm.Session, c catalog, keys map[string][]string) (snapshot, error) {
	out := snapshot{}
	for t, parts := range c {
		if _, ok := parts["view"]; ok {
			continue
		}
		cols, rows, err := texts(ctx, sess, "SELECT * FROM "+string(sess.Dialect().QuoteIdent(nil, t)))
		if err != nil {
			return nil, err
		}
		out[t] = map[string]map[string]string{}
		for _, r := range rows {
			m := map[string]string{}
			for i, col := range cols {
				m[col] = r[i]
			}
			var key []string
			for _, k := range keys[t] {
				key = append(key, m[k])
			}
			if len(key) == 0 {
				key = r
			}
			k := strings.Join(key, "|")
			for out[t][k] != nil { // no key keeps equal rows apart
				k += "'"
			}
			out[t][k] = m
		}
	}
	return out, nil
}

// lost says which rows or values of before are not in after. Columns that only after has are
// left to the caller, in added.
func (before snapshot) lost(after snapshot, renamed map[string]string, retyped func(table, col string) bool) error {
	for t, rows := range before {
		name := t
		if n, ok := renamed[t]; ok {
			name = n
		}
		now, ok := after[name]
		if !ok {
			return fmt.Errorf("table %s is gone", t)
		}
		if len(now) != len(rows) {
			return fmt.Errorf("table %s has %d rows, had %d", name, len(now), len(rows))
		}
		for k, r := range rows {
			if now[k] == nil {
				return fmt.Errorf("table %s: row %q is gone", name, k)
			}
			for col, v := range r {
				if got, ok := now[k][col]; (!ok || got != v) && !retyped(name, col) {
					return fmt.Errorf("table %s, row %q: column %s holds %q (there: %v), had %q", name, k, col, got, ok, v)
				}
			}
		}
	}
	return nil
}
