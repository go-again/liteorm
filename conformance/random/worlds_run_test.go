package random_test

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	liteorm "liteorm.org"
	"liteorm.org/dialect/postgres"
	"liteorm.org/migrate"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// people is one model of a version of a world.
type people interface {
	typ() reflect.Type
	table() string
	sync(ctx context.Context, sess liteorm.Session, opts ...orm.MigrateOption) error
	diff(ctx context.Context, sess liteorm.Session) (orm.Changes, error)
	generate(ctx context.Context, sess liteorm.Session) (up, down string, err error)
	create(ctx context.Context, sess liteorm.Session, v any) error
	count(ctx context.Context, sess liteorm.Session) (int, error)
}

type peopleModel[T any] struct{}

func peopleOf[T any]() people { return peopleModel[T]{} }

func (peopleModel[T]) typ() reflect.Type { return reflect.TypeFor[T]() }

func (peopleModel[T]) table() string {
	return any(*new(T)).(interface{ TableName() string }).TableName()
}

func (peopleModel[T]) sync(ctx context.Context, sess liteorm.Session, opts ...orm.MigrateOption) error {
	return orm.AutoMigrate[T](ctx, sess, opts...)
}

func (peopleModel[T]) diff(ctx context.Context, sess liteorm.Session) (orm.Changes, error) {
	return orm.Diff[T](ctx, sess)
}

func (peopleModel[T]) generate(ctx context.Context, sess liteorm.Session) (up, down string, err error) {
	return orm.GenerateMigration[T](ctx, sess)
}

func (peopleModel[T]) create(ctx context.Context, sess liteorm.Session, v any) error {
	return orm.NewRepo[T](sess).Create(ctx, v.(*T))
}

func (peopleModel[T]) count(ctx context.Context, sess liteorm.Session) (int, error) {
	got, err := query.Select[T](sess).All(ctx)
	return len(got), err
}

// worlds are the generated models by world and version, those a model refers to first.
var worlds = map[int][][]people{}

// linkTables are the join tables of the worlds.
var linkTables = map[int]string{}

func addWorld(w, version int, links string, models ...people) bool {
	linkTables[w] = links
	worlds[w] = append(worlds[w], models)
	return true
}

// versionsOf are the versions of a world, which may be an action world.
func versionsOf(world int) [][]people {
	if v, ok := actionWorlds[world]; ok {
		return v
	}
	return worlds[world]
}

// relation is a relation of a model as its tag says it.
type relationTag struct {
	field  reflect.StructField
	target reflect.Type
	opts   map[string]string
}

func optionsOf(tag string) (first string, opts map[string]string) {
	first, rest, _ := strings.Cut(tag, ",")
	opts = map[string]string{}
	for _, o := range append(strings.Split(rest, ","), first) {
		k, v, _ := strings.Cut(o, ":")
		opts[k] = v
	}
	return first, opts
}

func relationsOf(t reflect.Type) []relationTag {
	var out []relationTag
	for f := range t.Fields() {
		tag := f.Tag.Get("orm")
		if strings.HasPrefix(tag, "fk:") || strings.HasPrefix(tag, "m2m:") || strings.HasPrefix(tag, "polymorphic:") {
			_, opts := optionsOf(tag)
			out = append(out, relationTag{field: f, target: f.Type.Elem(), opts: opts})
		} else if tag := f.Tag.Get("gorm"); tag != "" {
			out = append(out, relationTag{field: f, target: f.Type.Elem(), opts: gormOptions(tag)})
		}
	}
	return out
}

// gormOptions are the options of a relation's gorm tag as an orm tag names them.
func gormOptions(tag string) map[string]string {
	opts := map[string]string{}
	for o := range strings.SplitSeq(tag, ";") {
		k, v, _ := strings.Cut(o, ":")
		switch k {
		case "foreignKey":
			opts["fk"] = snakeOf(v)
		case "references":
			opts["references"] = snakeOf(v)
		case "many2many":
			opts["m2m"] = v
		case "joinForeignKey":
			opts["joinfk"] = snakeOf(v)
		case "joinReferences":
			opts["joinref"] = snakeOf(v)
		case "constraint":
			for a := range strings.SplitSeq(v, ",") {
				k, v, _ := strings.Cut(a, ":")
				opts[strings.ToLower(k)] = v
			}
		}
	}
	return opts
}

func tableOf(t reflect.Type) string {
	return reflect.New(t).Interface().(interface{ TableName() string }).TableName()
}

func columnsOf(t reflect.Type) map[string]reflect.StructField {
	out := map[string]reflect.StructField{}
	rels := relationsOf(t)
	for f := range t.Fields() {
		if !slices.ContainsFunc(rels, func(r relationTag) bool { return r.field.Name == f.Name }) {
			name, _ := optionsOf(f.Tag.Get("orm"))
			out[name] = f
		}
	}
	return out
}

func keyColumns(t reflect.Type) []string {
	var out []string
	for f := range t.Fields() {
		name, opts := optionsOf(f.Tag.Get("orm"))
		if _, ok := opts["pk"]; ok {
			out = append(out, name)
		}
	}
	return out
}

// wantForeignKeys are the constraints that the documentation promises for new tables of models.
func wantForeignKeys(models []people, all bool) catalog {
	c, asked, refused := catalog{}, catalog{}, catalog{}
	actions := map[string][2]string{}
	add := func(table, col, ref, refCol string, r relationTag, belongsTo bool) {
		_, fk := r.opts["constraint"]
		del, d := r.opts["ondelete"]
		upd, u := r.opts["onupdate"]
		switch {
		case r.opts["constraint"] == "-":
			addForeignKey(refused, table, col, ref, refCol, "")
			return
		case fk || d || u:
			addForeignKey(asked, table, col, ref, refCol, "")
		case !all || !belongsTo:
			return
		}
		// Each side of a relation may say a part of it.
		part := table + fmt.Sprintf(" foreign key (%s) → %s (%s)", col, ref, refCol)
		had := actions[part]
		had[0], had[1] = cmp.Or(del, had[0]), cmp.Or(upd, had[1])
		actions[part] = had
		delete(c[table], strings.TrimPrefix(part, table+" "))
		addForeignKey(c, table, col, ref, refCol, "ON DELETE "+cmp.Or(had[0], "NO ACTION")+" ON UPDATE "+cmp.Or(had[1], "NO ACTION"))
	}
	for _, m := range models {
		t := m.typ()
		for _, r := range relationsOf(t) {
			switch {
			case r.opts["polymorphic"] != "":
			case r.opts["m2m"] != "":
				add(r.opts["m2m"], r.opts["joinfk"], tableOf(t), keyColumns(t)[0], r, false)
				add(r.opts["m2m"], r.opts["joinref"], tableOf(r.target), keyColumns(r.target)[0], r, false)
			default:
				if _, own := columnsOf(t)[r.opts["fk"]]; own && r.field.Type.Kind() == reflect.Pointer {
					add(tableOf(t), r.opts["fk"], tableOf(r.target), cmp.Or(r.opts["references"], keyColumns(r.target)[0]), r, true)
				} else {
					add(tableOf(r.target), r.opts["fk"], tableOf(t), cmp.Or(r.opts["references"], keyColumns(t)[0]), r, false)
				}
			}
		}
	}
	for t, parts := range refused {
		for p := range parts {
			if _, ok := asked[t][p]; !ok {
				delete(c[t], p)
			}
		}
	}
	return c
}

// nth is the nth value that a column of type t takes.
func nth(t reflect.Type, n int) reflect.Value {
	v := reflect.New(t).Elem()
	switch {
	case t.Kind() == reflect.Pointer:
		v.Set(reflect.New(t.Elem()))
		v.Elem().Set(nth(t.Elem(), n))
	case t == reflect.TypeFor[uuid.UUID]():
		v.Set(reflect.ValueOf(uuid.NewSHA1(uuid.Nil, binary.BigEndian.AppendUint32(nil, uint32(n)))))
	case t == reflect.TypeFor[time.Time]():
		v.Set(reflect.ValueOf(time.Date(2020, 1, 2, 3, 4, n, 0, time.UTC)))
	case t.Kind() == reflect.Struct:
		v.Field(0).Set(nth(t.Field(0).Type, n))
		v.Field(1).SetBool(true)
	case t.Kind() == reflect.Slice:
		v.SetBytes(fmt.Appendf(nil, "key-%012d", n))
	case t.Kind() == reflect.String:
		v.SetString(fmt.Sprintf("v%d", n))
	case t.Kind() == reflect.Float64:
		v.SetFloat(float64(n))
	case v.CanInt():
		v.SetInt(int64(n))
	case v.CanUint():
		v.SetUint(uint64(n))
	}
	return v
}

type worldMode int

const (
	worldAll       worldMode = iota // AutoMigrateAll
	worldEach                       // AutoMigrate of one after the other
	worldScript                     // GenerateMigration for the tables that exist, run by the migration runner
	worldRoundTrip                  // the same up, down and up
)

type worldStep struct {
	version                 int
	mode                    worldMode
	shuffle                 uint64 // the order of the models, 0 for the one they refer to one another
	keys, missing, replaces bool
	rows                    int
	seed                    uint64
}

func (st worldStep) String() string {
	return fmt.Sprintf("version %d by %s, shuffle %d, WithForeignKeys %v, WithMissingForeignKeys %v, WithReplaceChangedIndexes %v, %d rows", st.version, []string{"AutoMigrateAll", "AutoMigrate", "GenerateMigration", "GenerateMigration up, down, up"}[st.mode], st.shuffle, st.keys, st.missing, st.replaces, st.rows)
}

func (st worldStep) options() []orm.MigrateOption {
	var out []orm.MigrateOption
	if st.keys {
		out = append(out, orm.WithForeignKeys())
	}
	if st.missing {
		out = append(out, orm.WithMissingForeignKeys())
	}
	if st.replaces {
		out = append(out, orm.WithReplaceChangedIndexes())
	}
	return out
}

type worldRun struct {
	tr        *traits
	db, fresh *liteorm.DB
	ddl       *ddlObserver
	world     int
	stats     map[string]int
	serial    map[string]int // the last value given to each table
	keys      map[string][]string
	versions  uint64
	made      map[string][]reflect.Value // the rows of each table, as the models that wrote them
	acts      int                        // how many deletes and changes of keys follow each step
}

func (r *worldRun) models(st worldStep) []people {
	models := slices.Clone(versionsOf(r.world)[st.version])
	if st.shuffle != 0 {
		g := newGenerator(st.shuffle)
		g.Shuffle(len(models), func(i, j int) { models[i], models[j] = models[j], models[i] })
	}
	return models
}

// links is the join table of the world.
func (r *worldRun) links() string { return linkTables[r.world] }

func (st worldStep) migrate(ctx context.Context, db *liteorm.DB, models []people) error {
	if st.mode == worldEach {
		for _, m := range models {
			if err := m.sync(ctx, db, st.options()...); err != nil {
				return err
			}
		}
		return nil
	}
	return migrateAll(ctx, db, st, models)
}

func migrateAll(ctx context.Context, sess liteorm.Session, st worldStep, models []people) error {
	values := make([]any, len(models))
	for i, m := range models {
		values[i] = reflect.Zero(m.typ()).Interface()
	}
	return orm.AutoMigrateAll(ctx, sess, values, st.options()...)
}

// previousTable is the other name that the table of a model may have.
func previousTable(m people) string {
	return reflect.Zero(m.typ()).Interface().(orm.PreviousTableNamer).PreviousTableNames()[0]
}

// wipe drops everything in the database.
func wipe(ctx context.Context, db *liteorm.DB, tr *traits) error {
	if pool, ok := postgres.Pool(db); ok { // its connections know how the former tables were
		pool.Reset()
	}
	c, err := readCatalog(ctx, db, tr)
	if err != nil {
		return err
	}
	return db.RunPinned(ctx, func(db *liteorm.DB) error {
		quote := func(s string) string { return string(db.Dialect().QuoteIdent(nil, s)) }
		before, after := "SELECT 1", "SELECT 1"
		switch tr.name {
		case "sqlite":
			before, after = "PRAGMA foreign_keys=OFF", "PRAGMA foreign_keys=ON"
		case "mysql", "mariadb":
			before, after = "SET foreign_key_checks=0", "SET foreign_key_checks=1"
		case "mssql":
			before = "DECLARE @s nvarchar(max) = N''; SELECT @s += N'ALTER TABLE ' + quotename(object_name(parent_object_id)) + N' DROP CONSTRAINT ' + quotename(name) + N';' FROM sys.foreign_keys; EXEC(@s)"
		}
		if _, err := db.Exec(ctx, before); err != nil {
			return err
		}
		for t, parts := range c {
			stmt := "DROP TABLE " + quote(t)
			if _, ok := parts["view"]; ok {
				stmt = "DROP VIEW " + quote(t)
			}
			if tr.name == "postgres" {
				stmt = strings.Replace(stmt, " ", " ", 1) + " CASCADE"
				stmt = strings.Replace(strings.Replace(stmt, "DROP TABLE", "DROP TABLE IF EXISTS", 1), "DROP VIEW", "DROP VIEW IF EXISTS", 1)
			}
			if _, err := db.Exec(ctx, stmt); err != nil {
				return err
			}
		}
		_, err := db.Exec(ctx, after)
		return err
	})
}

// baseType is the type at the start of a column's definition, without its length.
func baseType(def string) string {
	for _, end := range []string{" notnull=", " nullable=", " NOT NULL", " DEFAULT", " COLLATE", " CHARACTER", " AUTO_INCREMENT"} {
		def, _, _ = strings.Cut(def, end)
	}
	def, rest, _ := strings.Cut(def, "(")
	if strings.HasSuffix(rest, "unsigned") {
		def += " unsigned"
	}
	return strings.TrimSpace(def)
}

var laxColumn = strings.NewReplacer(" notnull=true", " notnull=false", " notnull=1", " notnull=0", " nullable=false", " nullable=true", " NOT NULL", "", " DEFAULT NULL", "")

// hasDefault tells whether the column defined by def has a default other than NULL.
func hasDefault(def string) bool {
	m := columnDefault.FindStringSubmatch(def)
	return m != nil && !slices.Contains([]string{"", "none", "NULL", "(NULL)"}, m[1])
}

var columnDefault = regexp.MustCompile(`(?i)\bdefault[= ](\S*)`)

// typeOfKey is the type that the column part of a table has in c if the table, as new says, has
// a foreign key on it, and else "".
func typeOfKey(c catalog, new map[string]string, part string) string {
	for p := range new {
		if m := foreignKeyPart.FindStringSubmatch(p); m != nil && "column "+m[1] == part {
			return fullType(c[m[2]]["column "+m[3]])
		}
	}
	return ""
}

// compare checks the schema that a step left against the one before it and a new one.
func (r *worldRun) compare(st worldStep, models []people, before, after, fresh catalog, changed map[string][]orm.IndexChange) error {
	var bad []string
	note := func(format string, args ...any) { bad = append(bad, fmt.Sprintf(format, args...)) }
	isIndex := func(p string) bool { return strings.HasPrefix(p, "index") || strings.HasPrefix(p, "unique index") }
	mysql := r.tr.name == "mysql" || r.tr.name == "mariadb"
	for t, parts := range after {
		for p, def := range parts {
			had, was := before[t][p]
			want, wanted := fresh[t][p]
			switch {
			case was && had == def, wanted && want == def:
			case was:
				note("%s: %s was %q and is %q", t, p, had, def)
			case wanted && strings.HasPrefix(p, "column") && before[t] != nil && !hasDefault(want) && laxColumn.Replace(want) == laxColumn.Replace(def):
			case wanted && strings.HasPrefix(p, "column") && typeOfKey(after, fresh[t], p) == fullType(def) && (before[t] != nil && !hasDefault(want) || required(want) == required(def)):
			case wanted:
				note("%s: the new %s is %q, and %q in a new table", t, p, def, want)
			case mysql && strings.HasPrefix(p, "index"): // it comes with a foreign key
			default:
				note("%s: has %s %q, which neither the model nor the table before had", t, p, def)
			}
		}
	}
	for t, parts := range before {
		for p, def := range parts {
			if _, ok := after[t][p]; !ok && (!isIndex(p) || !st.replaces && !mysql) {
				note("%s: %s %q is gone", t, p, def)
			}
		}
	}
	for t, parts := range fresh {
		for p, def := range parts {
			if _, ok := after[t][p]; ok {
				continue
			}
			existed := before[t] != nil
			switch {
			case existed && strings.HasPrefix(p, "foreign key") && (!st.missing || r.tr.name == "sqlite"):
			case existed && isIndex(p) && slices.ContainsFunc(changed[t], func(x orm.IndexChange) bool {
				return mentions(p, x.Model.Columns)
			}):
			case mysql && strings.HasPrefix(p, "index"):
			case existed && (strings.HasPrefix(p, "primary key") || p == "autoincrement"):
			case existed && strings.HasPrefix(p, "CHECK") && r.checkIsOld(before[t], p):
			default:
				note("%s: lacks %s %q of a new table", t, p, def)
			}
		}
	}
	if len(bad) == 0 {
		return nil
	}
	slices.Sort(bad)
	return errors.New(strings.Join(bad, "\n  "))
}

// checkIsOld tells whether the column of a CHECK was there before.
func (r *worldRun) checkIsOld(before map[string]string, check string) bool {
	for _, col := range []string{"qty", "kind"} {
		if strings.Contains(check, col) {
			_, ok := before["column "+col]
			return ok
		}
	}
	return false
}

func mentions(part string, cols []string) bool {
	return !slices.ContainsFunc(cols, func(c string) bool { return !strings.Contains(part, c) })
}

// checkDiffs compares what Diff lists for each model with the catalog.
func (r *worldRun) checkDiffs(ctx context.Context, st worldStep, models []people, after, fresh catalog, changed map[string][]orm.IndexChange) error {
	for _, m := range models {
		ch, err := m.diff(ctx, r.db)
		if err != nil {
			return fmt.Errorf("Diff of %s: %w", m.typ().Name(), err)
		}
		bad := func(what string) error { return fmt.Errorf("Diff of %s: %s: %s", m.typ().Name(), what, summary(ch)) }
		if len(ch.Added) > 0 || len(ch.AddedIndexes) > 0 {
			return bad("it still adds something")
		}
		t := m.table()
		changed[t] = ch.ChangedIndexes
		if st.replaces && slices.ContainsFunc(ch.ChangedIndexes, func(x orm.IndexChange) bool { return x.Kept == "" }) {
			return bad("a changed index is left")
		}
		own := columnsOf(m.typ())
		for p, def := range after[t] {
			col, ok := strings.CutPrefix(p, "column ")
			if !ok {
				continue
			}
			_, inModel := own[col]
			removed := slices.ContainsFunc(ch.Removed, func(c orm.ColumnInfo) bool { return c.Name == col })
			if inModel == removed {
				return bad(fmt.Sprintf("the column %s is in the model: %v", col, inModel))
			}
			if !inModel {
				continue
			}
			listed := slices.ContainsFunc(ch.Changed, func(c orm.ColumnChange) bool { return c.Column == col })
			differs := baseType(def) != baseType(fresh[t][p])
			if listed != differs {
				return bad(fmt.Sprintf("the type of %s is %q and %q in a new table", col, def, fresh[t][p]))
			}
		}
	}
	return nil
}

// orphan tells whether a row of t refers to nothing by a foreign key of want.
func (r *worldRun) orphan(want catalog, rows snapshot) string {
	for t, parts := range want {
		for p := range parts {
			m := foreignKeyPart.FindStringSubmatch(p)
			if m == nil {
				continue
			}
			for _, row := range rows[t] {
				v, ok := row[m[1]]
				if !ok || v == "NULL" {
					continue
				}
				found := false
				for _, o := range rows[m[2]] {
					found = found || o[m[3]] == v
				}
				if !found {
					return t + " " + p + ": " + v
				}
			}
		}
	}
	return ""
}

var foreignKeyPart = regexp.MustCompile(`^foreign key \((.*)\) → (.*) \((.*)\)$`)

func (r *worldRun) state(ctx context.Context) (catalog, snapshot, error) {
	c, err := readCatalog(ctx, r.db, r.tr)
	if err != nil {
		return nil, nil, err
	}
	delete(c, "w_ledger")
	c.sameLinks(r.links())
	rows, err := readRows(ctx, r.db, c, r.keys)
	return c, rows, err
}

// expected tells whether err of a step is one that its rows, or what the tables are, explain.
func (r *worldRun) expected(st worldStep, err error, before, fresh catalog, rows snapshot) string {
	text := err.Error()
	switch {
	case r.tr.name == "sqlite" && st.missing && errors.Is(err, errors.ErrUnsupported):
		return "a foreign key that SQLite can't add"
	case errors.Is(err, liteorm.ErrForeignKey) && r.orphan(fresh, rows) != "":
		return "rows that refer to nothing"
	case errors.Is(err, liteorm.ErrUnique):
		return "rows that share a value"
	case strings.Contains(text, "multiple cascade paths"):
		return "cascades of SQL Server"
	}
	for t, parts := range fresh { // a foreign key between columns of different types
		for p := range parts {
			if m := foreignKeyPart.FindStringSubmatch(p); m != nil && strings.Contains(text, m[1]) {
				typeOf := func(t, c string) string {
					if def, ok := before[t]["column "+c]; ok {
						return fullType(def)
					}
					return fullType(fresh[t]["column "+c])
				}
				// A new column has the type of the key.
				if a, b := typeOf(t, m[1]), typeOf(m[2], m[3]); a != b && before[t]["column "+m[1]] != "" {
					return fmt.Sprintf("a foreign key from %s to %s", a, b)
				}
				if strings.Contains(before[t]["column "+m[1]], "NOT NULL") != strings.Contains(fresh[t]["column "+m[1]], "NOT NULL") || strings.Contains(before[t]["column "+m[1]], "nullable=false") != strings.Contains(fresh[t]["column "+m[1]], "nullable=false") {
					return "a foreign key that sets a column to NULL which can't be"
				}
			}
		}
	}
	return ""
}

func fullType(def string) string {
	for _, end := range []string{" notnull=", " nullable=", " NOT NULL", " DEFAULT", " COLLATE", " CHARACTER", " AUTO_INCREMENT"} {
		def, _, _ = strings.Cut(def, end)
	}
	return def
}

// scripts brings the tables that exist to the models by GenerateMigration and the runner.
func (r *worldRun) scripts(ctx context.Context, st worldStep, models []people, before catalog) error {
	for _, m := range models {
		if before[m.table()] == nil {
			continue
		}
		name := m.typ().Name()
		start, _, err := r.state(ctx)
		if err != nil {
			return err
		}
		up, down, err := m.generate(ctx, r.db)
		if err != nil {
			return fmt.Errorf("GenerateMigration of %s: %w", name, err)
		}
		r.versions++
		migs := []migrate.Migration{{Version: r.versions, Name: name, Up: up, Down: down}}
		if !strings.Contains(up, "ALTER") && !strings.Contains(up, "INDEX") || !runs(up) {
			continue // nothing to run, which the runner takes for an irreversible step
		}
		runner := migrate.New(r.db, migrate.WithLedgerTable("w_ledger"))
		if _, err := runner.Up(ctx, migs); err != nil {
			if force := runner.Force(ctx, r.versions-1); force != nil {
				return force
			}
			return fmt.Errorf("the up script of %s: %w\n%s", name, err, up)
		}
		r.stats["scripts run"]++
		if st.mode != worldRoundTrip {
			continue
		}
		r.stats["scripts run up, down and up"]++
		first, _, err := r.state(ctx)
		if err != nil {
			return err
		}
		if _, err := runner.Rollback(ctx, migs); err != nil {
			return fmt.Errorf("the down script of %s: %w\n%s", name, err, down)
		}
		back, _, err := r.state(ctx)
		if err != nil {
			return err
		}
		if d := start.difference(back); len(d) > 0 {
			return fmt.Errorf("after up and down of %s:\n  %s\nup:\n%s\ndown:\n%s", name, strings.Join(d, "\n  "), up, down)
		}
		if _, err := runner.Up(ctx, migs); err != nil {
			return fmt.Errorf("the up script of %s after up and down: %w", name, err)
		}
		second, _, err := r.state(ctx)
		if err != nil {
			return err
		}
		if d := first.difference(second); len(d) > 0 {
			return fmt.Errorf("after up, down and up of %s:\n  %s\nup:\n%s\ndown:\n%s", name, strings.Join(d, "\n  "), up, down)
		}
	}
	return nil
}

// runs tells whether a script has a statement.
func runs(script string) bool {
	return slices.ContainsFunc(strings.Split(script, "\n"), func(l string) bool { return l != "" && !strings.HasPrefix(l, "--") })
}

func (r *worldRun) step(ctx context.Context, st worldStep) error {
	models := r.models(st)
	for _, m := range models {
		r.keys[m.table()] = keyColumns(m.typ())
	}
	if err := wipe(ctx, r.fresh, r.tr); err != nil {
		return err
	}
	if err := st.migrate(ctx, r.fresh, models); err != nil {
		r.stats["refused for new tables: "+withoutNames(err)]++
		return nil
	}
	fresh, err := readCatalog(ctx, r.fresh, r.tr)
	if err != nil {
		return err
	}
	fresh.sameLinks(r.links())
	if st.mode != worldEach {
		got, want := catalog{}, wantForeignKeys(models, st.keys)
		for t, parts := range fresh {
			for p, def := range parts {
				if strings.HasPrefix(p, "foreign key") {
					got.add(t, p, def)
				}
			}
		}
		for t := range want {
			if len(want[t]) == 0 {
				delete(want, t)
			}
		}
		if d := got.difference(want); len(d) > 0 {
			return fmt.Errorf("a new schema and the tags of the models: %s", strings.Join(d, "\n  "))
		}
	}
	before, rows, err := r.state(ctx)
	if err != nil {
		return err
	}
	renamed := map[string]string{}
	for _, m := range models {
		prev := previousTable(m)
		if before[m.table()] == nil && before[prev] != nil {
			renamed[prev] = m.table()
			r.keys[m.table()] = keyColumns(m.typ())
		}
	}
	if len(renamed) > 0 {
		r.stats["renames"]++
		if st.mode >= worldScript {
			st.mode = worldAll
		}
		for from, to := range renamed {
			before.rename(from, to)
			r.serial[to] = r.serial[from]
			if r.acts > 0 {
				r.made[to] = slices.Clone(r.made[from])
			}
		}
	}
	if st.mode >= worldScript {
		if err := r.scripts(ctx, st, models, before); err != nil {
			if errors.Is(err, liteorm.ErrUnique) {
				return r.startOver(ctx, st, rows, renamed)
			}
			return err
		}
		for _, m := range models {
			if before[m.table()] == nil {
				continue
			}
			ch, err := m.diff(ctx, r.db)
			if err != nil {
				return err
			}
			if len(ch.Added) > 0 || len(ch.AddedIndexes) > 0 || slices.ContainsFunc(ch.ChangedIndexes, func(x orm.IndexChange) bool { return x.Kept == "" }) {
				return fmt.Errorf("after the script of %s: %s", m.typ().Name(), summary(ch))
			}
		}
		st.replaces = true // the script does
	}
	if err := st.migrate(ctx, r.db, models); err != nil {
		moved := maps.Clone(rows)
		for from, to := range renamed {
			moved[to] = rows[from]
		}
		why := r.expected(st, err, before, fresh, moved)
		if why == "" {
			return fmt.Errorf("the models can be created, but not reached: %w", err)
		}
		r.stats["refused: "+why]++
		now, _, serr := r.state(ctx)
		if serr != nil {
			return serr
		}
		if st.missing && errors.Is(err, errors.ErrUnsupported) {
			if len(renamed) > 0 {
				back := before.clone()
				for from, to := range renamed {
					back.rename(to, from)
				}
				before = back
			}
			if d := before.difference(now); len(d) > 0 && st.mode == worldAll {
				return fmt.Errorf("%w, but something changed: %q", err, d)
			}
			st.missing = false
			return r.step(ctx, st)
		}
		if strings.HasPrefix(why, "rows") {
			return r.startOver(ctx, st, rows, renamed)
		}
		if st.missing {
			st.missing = false
			return r.step(ctx, st)
		}
		return nil
	}
	after, now, err := r.state(ctx)
	if err != nil {
		return err
	}
	if err := rows.lost(now, renamed, func(string, string) bool { return false }); err != nil {
		return err
	}
	changed := map[string][]orm.IndexChange{}
	if err := r.checkDiffs(ctx, st, models, after, fresh, changed); err != nil {
		return err
	}
	if err := r.compare(st, models, before, after, fresh, changed); err != nil {
		return err
	}
	r.ddl.stmts = nil
	if err := st.migrate(ctx, r.db, models); err != nil {
		return fmt.Errorf("a second time: %w", err)
	}
	if len(r.ddl.stmts) > 0 {
		return fmt.Errorf("a second migration ran %q", r.ddl.stmts)
	}
	r.stats["steps"]++
	if err := r.insert(ctx, st, after, now); err != nil {
		return err
	}
	if err := r.probe(ctx, models, after); err != nil || r.acts == 0 {
		return err
	}
	return r.actions(ctx, st, r.acts)
}

// startOver goes on after a step that the rows made impossible: they are all there, and
// without them the step succeeds.
func (r *worldRun) startOver(ctx context.Context, st worldStep, rows snapshot, renamed map[string]string) error {
	c, now, err := r.state(ctx)
	if err != nil {
		return err
	}
	still := map[string]string{}
	for from, to := range renamed {
		if now[to] != nil {
			still[from] = to
		}
	}
	if err := rows.lost(now, still, func(string, string) bool { return false }); err != nil {
		return fmt.Errorf("after a failure: %w", err)
	}
	r.stats["started over"]++
	if err := r.db.RunPinned(ctx, func(db *liteorm.DB) error {
		for range len(c) + 1 {
			var failed error
			for t := range c {
				col := ""
				for p := range c[t] {
					if m := foreignKeyPart.FindStringSubmatch(p); m != nil && m[2] == t && strings.Contains(m[1], "parent") {
						col = m[1]
					}
				}
				q := func(s string) string { return string(db.Dialect().QuoteIdent(nil, s)) }
				if col != "" {
					if _, err := db.Exec(ctx, "UPDATE "+q(t)+" SET "+q(col)+" = NULL"); err != nil {
						return err
					}
				}
				if _, err := db.Exec(ctx, "DELETE FROM "+q(t)); err != nil {
					failed = err
				}
			}
			if failed == nil {
				return nil
			}
			err = failed
		}
		return err
	}); err != nil {
		return err
	}
	clear(r.made)
	return r.step(ctx, st)
}

// insert writes rows through the models of a step.
func (r *worldRun) insert(ctx context.Context, st worldStep, live catalog, rows snapshot) error {
	g := newGenerator(st.seed)
	models := versionsOf(r.world)[st.version] // those a row refers to first
	for range st.rows {
		for _, m := range models {
			t := m.table()
			r.serial[t]++
			v := reflect.New(m.typ())
			enforced := map[string]bool{}
			for p := range live[t] {
				if k := foreignKeyPart.FindStringSubmatch(p); k != nil {
					enforced[k[1]] = true
				}
			}
			skip := false
			cols := columnsOf(m.typ())
			for _, name := range slices.Sorted(maps.Keys(cols)) {
				f := cols[name]
				to := v.Elem().FieldByIndex(f.Index)
				target := ""
				switch name {
				case "owner_id", "owner_slug":
					target = tableNamed(models, "Owner")
				case "parent_id", "item_id", "notable_id":
					target = tableNamed(models, "Item")
				case "tag_code":
					target = tableNamed(models, "Tag")
				case "deleted_at":
					continue
				case "notable_type":
					to.SetString("item")
					continue
				case "tenant_id": // a part of a key, which several rows share
					to.SetInt(int64(1 + r.serial[t]%2))
					continue
				}
				_, opts := optionsOf(f.Tag.Get("orm"))
				n := r.serial[t]
				if target != "" {
					null := f.Type.Kind() == reflect.Pointer || f.Type.Kind() == reflect.Slice
					_, key := opts["pk"]
					switch {
					case null && !key && g.chance(25):
						continue
					case r.serial[target] == 0 || target == t && r.serial[t] == 1:
						if null && !key {
							continue
						}
						skip = true
						continue
					case !enforced[name] && g.chance(8):
						n = 90 // refers to nothing
					default:
						n = 1 + g.IntN(r.serial[target])
						if target == t {
							n = 1 + g.IntN(r.serial[t]-1)
						}
						if name == "tag_code" && key {
							n = 1 + (r.serial[t]-1)%r.serial[target]
						}
					}
				}
				to.Set(nth(f.Type, n))
			}
			if skip {
				r.serial[t]--
				continue
			}
			if err := m.create(ctx, r.db, v.Interface()); err != nil {
				r.serial[t]--
				why := ""
				switch {
				case strings.Contains(err.Error(), "IDENTITY_INSERT"):
					why = "a key that the table numbers"
				case errors.Is(err, liteorm.ErrNotNull):
					v, _ := liteorm.ViolationOf(err)
					if len(v.Columns) != 1 || !required(live[t]["column "+v.Columns[0]]) {
						break
					}
					f, has := columnsOf(m.typ())[v.Columns[0]]
					switch _, opts := optionsOf(f.Tag.Get("orm")); {
					case !has:
						why = "a required column that the version lacks"
					case opts["pk"] != "" || v.Columns[0] == "id":
						why = "a key that the table doesn't number"
					case f.Type.Kind() == reflect.Pointer || f.Type.Kind() == reflect.Slice:
						why = "a NULL for a column that is required in the table"
					}
				case errors.Is(err, liteorm.ErrForeignKey):
					why = "a row that isn't there"
				case errors.Is(err, liteorm.ErrUnique) && t == tableNamed(models, "Link"):
					why = "a link that is there"
				case errors.Is(err, liteorm.ErrUnique):
					why = "a unique value"
				}
				if why == "" {
					return fmt.Errorf("an insert into %s: %w", t, err)
				}
				r.stats["insert: "+why]++
				continue
			}
			if r.acts > 0 {
				r.made[t] = append(r.made[t], v.Elem())
			}
			r.stats["rows"]++
		}
	}
	return nil
}

// required tells whether the definition of a column has NOT NULL.
func required(def string) bool {
	return slices.ContainsFunc([]string{"NOT NULL", "notnull=true", "notnull=1", "nullable=false"}, func(s string) bool { return strings.Contains(def, s) })
}

func tableNamed(models []people, suffix string) string {
	for _, m := range models {
		if strings.HasSuffix(m.typ().Name(), suffix) {
			return m.table()
		}
	}
	return ""
}

var errUndo = errors.New("undo")

// probe breaks each live foreign key of the models' tables once.
func (r *worldRun) probe(ctx context.Context, models []people, live catalog) error {
	d := r.db.Dialect()
	q := func(s string) string { return string(d.QuoteIdent(nil, s)) }
	for _, m := range models {
		t := m.table()
		for p := range live[t] {
			k := foreignKeyPart.FindStringSubmatch(p)
			if k == nil {
				continue
			}
			f, ok := columnsOf(m.typ())[k[1]]
			if !ok {
				continue
			}
			err := liteorm.Transaction(ctx, r.db, func(tx *liteorm.Tx) error {
				res, err := tx.Exec(ctx, "UPDATE "+q(t)+" SET "+q(k[1])+" = "+string(d.AppendPlaceholder(nil, 1)), nth(f.Type, 91).Interface())
				if err != nil {
					return err
				}
				if res.RowsAffected() == 0 {
					return errUndo
				}
				return nil
			})
			switch {
			case err == nil:
				return fmt.Errorf("%s: %s lets a row refer to nothing", t, p)
			case errors.Is(err, errUndo), errors.Is(err, liteorm.ErrUnique):
			case errors.Is(err, liteorm.ErrForeignKey):
				r.stats["foreign keys enforced"]++
			default:
				return fmt.Errorf("%s: breaking %s: %w", t, p, err)
			}
		}
	}
	return nil
}

var generatedNames = regexp.MustCompile(`W\d+V\d+|"[^"]*"|'[^']*'|\[[^\]]*\]|[a-z_A-Z]+\.[a-z_]+|[0-9]+`)

func withoutNames(err error) string {
	s := generatedNames.ReplaceAllString(err.Error(), "#")
	return s[max(0, len(s)-200):]
}

func (r *worldRun) run(ctx context.Context, world int, steps []worldStep) error {
	if err := wipe(ctx, r.db, r.tr); err != nil {
		return err
	}
	r.world, r.serial, r.keys, r.versions = world, map[string]int{}, map[string][]string{}, 0
	r.made = map[string][]reflect.Value{}
	for i, st := range steps {
		if err := r.step(ctx, st); err != nil {
			return fmt.Errorf("step %d, %v: %w", i+1, st, err)
		}
	}
	return nil
}

func (g *generator) worldSteps(world, n int) []worldStep {
	out := make([]worldStep, n)
	for i := range out {
		out[i] = worldStep{version: g.IntN(len(versionsOf(world))), mode: worldMode(g.weighted(45, 15, 15, 25)), keys: g.chance(40), missing: g.chance(40), replaces: g.chance(40), rows: 2, seed: g.Uint64()}
		if g.chance(30) {
			out[i].shuffle = g.Uint64() | 1
		}
	}
	return out
}

// TestRandomWorlds takes several tables with rows, which refer to one another, through random
// versions of their models. The schema it arrives at is compared with that of new tables and
// with the one before, by the catalog of the database: what the models add has to be there,
// what was there has to stay, with every row, a second migration has to run nothing, Diff has
// to list the rest, and the foreign keys have to be enforced. The variables are those of
// TestRandom.
func TestRandomWorlds(t *testing.T) {
	first, count, size := envInt("LITEORM_RANDOM_SEED", 1), envInt("LITEORM_RANDOM_SEEDS", 4), envInt("LITEORM_RANDOM_STEPS", 3)
	keep := os.Getenv("LITEORM_RANDOM_KEEP") != ""
	second := targets(t)
	for i, tg := range targets(t) {
		t.Run(tg.traits.name, func(t *testing.T) {
			ctx := context.Background()
			r := &worldRun{tr: &tg.traits, ddl: &ddlObserver{}, stats: map[string]int{}}
			var err error
			if r.db, err = tg.open(ctx, time.Now, liteorm.WithObserver(r.ddl)); err != nil {
				t.Fatal(err)
			}
			defer r.db.Close()
			if r.fresh, err = second[i].open(ctx, time.Now); err != nil {
				t.Fatal(err)
			}
			defer r.fresh.Close()
			seen := map[string]int{}
			for seed := uint64(first); seed < uint64(first+count); seed++ {
				world := int(seed) % len(worlds)
				steps := newGenerator(seed).worldSteps(world, size)
				err := r.run(ctx, world, steps)
				if err == nil {
					continue
				}
				key := worldFailure(err)
				if seen[key]++; seen[key] > 1 {
					continue
				}
				steps, err = r.shrink(ctx, world, steps, err)
				t.Errorf("%s: seed %d, world %d, %d steps after shrinking: %v\n%s", tg.traits.name, seed, world, len(steps), steps, err)
				if !keep {
					break
				}
			}
			for _, k := range slices.Sorted(maps.Keys(r.stats)) {
				t.Logf("%6d %s", r.stats[k], k)
			}
			for k, n := range seen {
				t.Logf("%5d x %s", n, k)
			}
		})
	}
}

func worldFailure(err error) string {
	_, text, _ := strings.Cut(err.Error(), " rows: ")
	text, _, _ = strings.Cut(text, "\n")
	return generatedNames.ReplaceAllString(text, "#")
}

func (r *worldRun) shrink(ctx context.Context, world int, steps []worldStep, failed error) ([]worldStep, error) {
	key := worldFailure(failed)
	try := func(cand []worldStep) bool {
		err := r.run(ctx, world, cand)
		if err == nil || worldFailure(err) != key {
			return false
		}
		steps, failed = cand, err
		return true
	}
	for again := true; again; {
		again = false
		for i := len(steps) - 1; i >= 0; i-- {
			if len(steps) > 1 && try(without(steps, i)) {
				again = true
				continue
			}
			for _, simpler := range []func(*worldStep){
				func(s *worldStep) { s.rows = 0 }, func(s *worldStep) { s.mode = worldAll }, func(s *worldStep) { s.mode = worldScript },
				func(s *worldStep) { s.shuffle = 0 }, func(s *worldStep) { s.missing = false }, func(s *worldStep) { s.replaces = false }, func(s *worldStep) { s.keys = false },
			} {
				cand := slices.Clone(steps)
				simpler(&cand[i])
				if cand[i] != steps[i] && (steps[i].mode != worldAll || cand[i].mode != worldScript) {
					again = try(cand) || again
				}
			}
		}
	}
	return steps, failed
}
