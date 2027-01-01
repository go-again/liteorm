package random_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/gen"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// gScalars has a field of each Go type that LiteORM gives a column type of its own.
type gScalars struct {
	ID     int64         `orm:"id,pk"`
	F32    float32       `orm:"f32"`
	F64    float64       `orm:"f64"`
	U8     uint8         `orm:"u8"`
	U16    uint16        `orm:"u16"`
	U32    uint32        `orm:"u32,uniqueindex"`
	U64    uint64        `orm:"u64"`
	I8     int8          `orm:"i8"`
	Dec    string        `gorm:"column:dec;type:decimal(20,6);index"`
	UUID   uuid.UUID     `orm:"uuid"`
	Maybe  *uuid.UUID    `orm:"maybe,unique"`
	Day    time.Time     `orm:"day,type:date"`
	Took   time.Duration `orm:"took"`
	On     bool          `orm:"is_on"`
	Seen   *bool         `orm:"seen"`
	Blob   []byte        `orm:"blob_col"`
	Fixed  []byte        `orm:"fixed,size:16,unique"`
	Needed []byte        `orm:"needed,size:16,notnull,index"`
	Meta   Meta          `orm:"meta,codec:json"`
	Text   string        `orm:"txt,size:max"`
	Short  string        `orm:"short,size:30,notnull,uniqueindex:ux_g_short_u8:2"`
	Rank   int16         `orm:"rank,uniqueindex:ux_g_short_u8:1:desc"`
}

func (gScalars) TableName() string { return "g scalars" }

// gParts has a key of two columns, and names that tags have a use for.
type gParts struct {
	Code  string     `orm:"code,pk,size:20"`
	Part  int32      `orm:"part,pk"`
	Group string     `orm:"group,size:20,index"`
	Small *float32   `orm:"small"`
	When  *time.Time `gorm:"column:when;precision:3"`
	First int64      `orm:"1st,index:1st:2"`
	PK    string     `orm:"column:pk,size:10,index:1st:1"`
	Index *int32     `orm:"column:index,uniqueindex:desc:1"`
	Table string     `orm:"tablename,size:10"`
}

func (gParts) TableName() string { return "g_parts" }

type gUUIDKey struct {
	ID  uuid.UUID `orm:"id,pk"`
	Ref []byte    `orm:"ref,size:16,index"`
}

func (gUUIDKey) TableName() string { return "g_uuids" }

type gNarrowKey struct {
	Key uint32  `orm:"key,pk,noauto"`
	S   *string `orm:"s"`
}

func (gNarrowKey) TableName() string { return "g_narrow" }

// genSource is a schema with rows to generate models from.
type genSource struct {
	name string
	// create makes its tables, which are those of the database then. It returns their keys.
	create func(ctx context.Context, db *liteorm.DB) (keys map[string][]string, err error)
	// kept are the names of the indexes that no tag can declare.
	kept []string
	// unfound are the columns, as table.column, whose values the server doesn't compare with a
	// parameter as they were read, or not at all.
	unfound []string
	// stamped are the columns, as table.column, that the server gives a new value at each write.
	stamped []string
	// differs are the parts of the original that a new table of the model lacks or has in
	// another form, each as a text of the line that says so.
	differs []string
}

func modelSource(name string, models ...people) genSource {
	return genSource{name: name, create: func(ctx context.Context, db *liteorm.DB) (map[string][]string, error) {
		keys := map[string][]string{}
		for _, m := range models {
			if err := m.sync(ctx, db); err != nil {
				return nil, err
			}
			keys[m.table()] = keyColumns(m.typ())
			for n := 1; n <= 3; n++ {
				v := reflect.New(m.typ())
				fillRow(v.Elem(), n)
				if err := m.create(ctx, db, v.Interface()); err != nil {
					return nil, fmt.Errorf("row %d of %s: %w", n, m.table(), err)
				}
			}
		}
		return keys, nil
	}}
}

// shapeSource is a table of a generated shape.
func shapeModelSource(i int) genSource {
	s := shapes[i]
	return genSource{name: fmt.Sprintf("shape %d", i), create: func(ctx context.Context, db *liteorm.DB) (map[string][]string, error) {
		return map[string][]string{"rnd_shapes": {"id"}}, s.sync(ctx, db, false)
	}}
}

// worldSource is the first version of a world that the server takes, with rows, and with the
// columns and indexes of strangers.
func worldModelSource(tg, second *target, seed uint64) genSource {
	return genSource{name: fmt.Sprintf("world of seed %d", seed), create: func(ctx context.Context, db *liteorm.DB) (map[string][]string, error) {
		r := &worldRun{tr: &tg.traits, db: db, ddl: &ddlObserver{}, stats: map[string]int{}, serial: map[string]int{}, keys: map[string][]string{}, world: int(seed) % len(worlds)}
		var err error
		if r.fresh, err = second.open(ctx, time.Now); err != nil {
			return nil, err
		}
		defer r.fresh.Close()
		st := newGenerator(seed).worldSteps(r.world, 1)[0]
		st.mode = worldAll
		if err := r.step(ctx, st); err != nil {
			return nil, err
		}
		c, _, err := r.state(ctx)
		if err != nil || len(c) == 0 {
			return nil, err
		}
		return r.keys, r.strangers(ctx, c)
	}}
}

// fillRow fills the struct v with the nth row, in which the second has NULLs and the third
// an empty slice.
func fillRow(v reflect.Value, n int) {
	for i := range v.NumField() {
		f := v.Type().Field(i)
		tag := f.Tag.Get("orm")
		name, opts := optionsOf(tag)
		if tag == "" {
			name = strings.ToLower(f.Name) // that of a gorm tag's column
		}
		if strings.Contains(tag, "softdelete") && n != 1 {
			continue
		}
		fillCell(v.Field(i), name, opts, n)
	}
}

func fillCell(v reflect.Value, name string, opts map[string]string, n int) {
	t := v.Type()
	switch {
	case t == reflect.TypeFor[time.Time]():
		at := time.Date(2026, 3, 4, 5, 6, 7+n, 123456000, time.UTC)
		if opts["type"] == "date" {
			at = time.Date(2026, 3, 4+n, 0, 0, 0, 0, time.UTC)
		}
		v.Set(reflect.ValueOf(at))
	case t == reflect.TypeFor[Meta]():
		v.Set(reflect.ValueOf(Meta{A: n, B: []string{"x", "é"}}))
	case t.Kind() == reflect.Array:
		v.Set(nth(t, n))
	case t.Kind() == reflect.Slice:
		if opts["size"] != "" {
			v.SetBytes(fmt.Appendf(nil, "0123456789abcd%02d", n))
		} else if n != 2 {
			v.SetBytes([]byte{0, 255, 128, byte(n)})
		}
	case t.Kind() == reflect.Pointer:
		if n != 2 {
			v.Set(reflect.New(t.Elem()))
			fillCell(v.Elem(), name, opts, n)
		}
	case t.Kind() == reflect.Bool:
		v.SetBool(n%2 == 1)
	case v.CanInt():
		x := int64(1)<<(t.Bits()-1) - 1 - int64(n)
		if name == "id" || name == "qty" || name == "span" {
			x = int64(n)
		}
		v.SetInt(x)
	case v.CanUint():
		v.SetUint(uint64(1)<<(t.Bits()-1) - 1 - uint64(n))
	case t.Kind() == reflect.Float32:
		v.SetFloat(float64(float32(0.1) * float32(n)))
	case t.Kind() == reflect.Float64:
		v.SetFloat([]float64{0, 0.1, 1.5, 123456.789}[n])
	case t.Kind() == reflect.String:
		s := fmt.Sprintf("é%d", n)
		switch {
		case name == "dec":
			s = fmt.Sprintf("%d.125000", n)
		case name == "state", opts["check"] != "":
			s = "a"
		}
		v.SetString(s)
	}
}

// generatedModel is a compiled model that gen.FromDB wrote. See TestGeneratedModels.
type generatedModel struct {
	backend, source string
	kept            []string // the indexes that its comment names
	defaults        []string // the columns whose defaults it names
	model           interface {
		people
		save(ctx context.Context, sess liteorm.Session, stamped []string) (rows any, err error)
		find(ctx context.Context, sess liteorm.Session, but []string) error
		copy(ctx context.Context, sess liteorm.Session, rows any) error
	}
}

var generatedModels []generatedModel

func generatedOf[T any]() generatedPeople[T] { return generatedPeople[T]{} }

var _ = generatedModel{model: generatedOf[gUUIDKey]()} // as the file of TestGeneratedModels has them

type generatedPeople[T any] struct{ peopleModel[T] }

// save writes every row back as it is read, and returns them. On a database that returns the
// rows of an UPDATE it is given what it wrote.
func (generatedPeople[T]) save(ctx context.Context, sess liteorm.Session, stamped []string) (any, error) {
	repo := orm.NewRepo[T](sess)
	rows, err := repo.Find(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading: %w", err)
	}
	s, err := orm.SchemaOf[T]()
	if err != nil {
		return nil, err
	}
	if len(s.PKs) == 0 {
		return rows, nil
	}
	var column *orm.Field
	for _, f := range s.Fields {
		if f.Updatable && !f.PrimaryKey && column == nil {
			column = f
		}
	}
	returns := sess.Dialect().Features()&(dialect.FeatReturning|dialect.FeatOutput) != 0
	for i := range rows {
		if column == nil {
			break
		}
		if err := repo.Update(ctx, &rows[i]); err != nil {
			return nil, fmt.Errorf("saving row %d: %w", i, err)
		}
		if !returns {
			continue
		}
		row := reflect.ValueOf(&rows[i]).Elem()
		update := func() *query.UpdateBuilder[T] {
			u := query.Update[T](sess).Set(query.Col[any](column.Column).To(row.FieldByIndex(column.GoIndex).Interface()))
			for _, k := range s.PKs {
				u.Filter(query.Col[any](k.Column).Eq(row.FieldByIndex(k.GoIndex).Interface()))
			}
			return u
		}
		got, err := update().Returning(ctx)
		if err == nil {
			var ch []query.Change[T]
			if ch, err = update().ReturningChanges(ctx); errors.Is(err, errors.ErrUnsupported) {
				err = nil
			} else if err == nil {
				got = append(got, ch[0].Before)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("updating row %d with its values returned: %w", i, err)
		}
		for _, g := range got {
			for _, f := range s.Fields {
				if a, b := reflect.ValueOf(g).FieldByIndex(f.GoIndex).Interface(), row.FieldByIndex(f.GoIndex).Interface(); !sameValue(a, b) && !slices.Contains(stamped, s.Table+"."+f.Column) {
					return nil, fmt.Errorf("an update of row %d returned %v for %s, which is %v", i, a, f.Column, b)
				}
			}
		}
	}
	return rows, nil
}

// sameValue reports whether two values of a field are equal. Two times are when they are the
// same instant, since a DATETIMEOFFSET is written in UTC.
func sameValue(a, b any) bool {
	timeOf := func(v any) (time.Time, bool) {
		if p, ok := v.(*time.Time); ok && p != nil {
			return *p, true
		}
		t, ok := v.(time.Time)
		return t, ok
	}
	at, ok := timeOf(a)
	bt, both := timeOf(b)
	return ok && both && at.Equal(bt) || reflect.DeepEqual(a, b)
}

// copy creates rows, those of save, in a new table, and reads the values back.
func (generatedPeople[T]) copy(ctx context.Context, sess liteorm.Session, rows any) error {
	s, err := orm.SchemaOf[T]()
	if err != nil {
		return err
	}
	for i, r := range rows.([]T) {
		stored := r
		if err := orm.NewRepo[T](sess).Create(ctx, &stored); err != nil {
			return fmt.Errorf("creating row %d in a new table: %w", i, err)
		}
		q := query.Select[T](sess)
		for _, k := range s.PKs {
			q.Filter(query.Col[any](k.Column).Eq(reflect.ValueOf(stored).FieldByIndex(k.GoIndex).Interface()))
		}
		got, err := q.All(ctx)
		if err != nil {
			return fmt.Errorf("reading row %d of a new table: %w", i, err)
		}
		if len(s.PKs) == 0 {
			continue
		}
		for _, f := range s.Fields {
			if a, b := reflect.ValueOf(got[0]).FieldByIndex(f.GoIndex).Interface(), reflect.ValueOf(r).FieldByIndex(f.GoIndex).Interface(); !sameValue(a, b) && f.Creatable && !f.AutoIncrement {
				return fmt.Errorf("row %d of a new table has %v for %s, want %v", i, a, f.Column, b)
			}
		}
	}
	return nil
}

// find looks for each row by each value it has, which a typed condition binds as the type
// that the tag of its field declares. It leaves the columns in but out, and says so if one of
// them could be found.
func (generatedPeople[T]) find(ctx context.Context, sess liteorm.Session, but []string) error {
	rows, err := query.Select[T](sess).All(ctx)
	if err != nil {
		return err
	}
	s, err := orm.SchemaOf[T]()
	if err != nil {
		return err
	}
	var bad []string
	missed := map[string]bool{}
	for i := range rows {
		for _, f := range s.Fields {
			v := reflect.ValueOf(&rows[i]).Elem().FieldByIndex(f.GoIndex)
			for v.Kind() == reflect.Pointer && !v.IsNil() {
				v = v.Elem()
			}
			if v.Kind() == reflect.Pointer || v.Kind() == reflect.Slice && v.IsNil() {
				continue
			}
			column := s.Table + "." + f.Column
			same, err := query.Select[T](sess).Filter(query.Col[any](f.Column).Eq(v.Interface())).All(ctx)
			found := err == nil && slices.ContainsFunc(same, func(r T) bool { return reflect.DeepEqual(r, rows[i]) })
			missed[column] = missed[column] || !found
			if !found && !slices.Contains(but, column) {
				bad = append(bad, fmt.Sprintf("no row with %s = %v: %v", f.Column, v, err))
			}
		}
	}
	for _, column := range but {
		if had, ok := missed[column]; ok && !had {
			bad = append(bad, "every row was found by "+column)
		}
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "\n  "))
	}
	return nil
}

// declaredPart is the type at the start of a column's definition, with its lengths.
var declaredPart = regexp.MustCompile(`^(.*?)(?: notnull=| nullable=| NOT NULL| NULL| DEFAULT| COLLATE| CHARACTER SET| AUTO_INCREMENT| GENERATED| CHECK| COMMENT| ON UPDATE| /\*|$)`)

// computedPart matches the definition of a column whose value the database computes, for which
// a new table of the model has a plain one that can hold a NULL.
var computedPart = regexp.MustCompile(` GENERATED | generated=[^ ]| hidden=[23]| computed=[^ ]`)

// defaultPart matches the default in the definition of a column, and defaultNoise what the
// database writes around the constant in it or not, depending on how it was given.
var (
	defaultPart  = regexp.MustCompile(` (?:default=(.*) (?:identity|key|computed)=| ?DEFAULT (\('.*'\)|'(?:[^']|'')*'|\S+))`)
	defaultNoise = regexp.MustCompile(`::[\w "]+(\(\d+(,\d+)?\))?|[()']|\bN'|\b_utf8mb4\b`)
)

// defaultOf returns the constant that a column has by default, "" for none.
func defaultOf(def string) string {
	m := defaultPart.FindStringSubmatch(def)
	if m == nil {
		return ""
	}
	switch v := strings.ToLower(defaultNoise.ReplaceAllString(m[1]+m[2], "")); v {
	case "none", "null":
		return ""
	case "true", "b1":
		return "1"
	case "false", "b0":
		return "0"
	default:
		return v
	}
}

// typesAndIndexes returns what a model that gen.FromDB wrote says of the table: the types of
// its columns, which are NOT NULL and the defaults but for those of the columns in but, its key
// and its indexes. SQLite keeps the letter case of a type as written.
func (c catalog) typesAndIndexes(table string, tr *traits, but []string) catalog {
	out := catalog{table: {}}
	for p, def := range c[table] {
		switch {
		case strings.HasPrefix(p, "column "):
			null := ""
			if required(def) && !computedPart.MatchString(def) {
				null = " NOT NULL"
			}
			if v := defaultOf(def); v != "" && !computedPart.MatchString(def) && !strings.HasPrefix(v, "nextval") && !slices.Contains(but, strings.TrimPrefix(p, "column ")) {
				null += " DEFAULT " + v
			}
			def = declaredPart.FindStringSubmatch(def)[1] + null
			if tr.name == "sqlite" {
				def = strings.ToLower(def)
			}
			out[table][p] = def
		case strings.HasPrefix(p, "index"), strings.HasPrefix(p, "unique index"), strings.HasPrefix(p, "fulltext index"), strings.HasPrefix(p, "primary key"):
			out[table][p] = ""
		}
	}
	return out
}

// keptIndex matches a line of a model's comment on an index that the tags don't declare.
var keptIndex = regexp.MustCompile(`(?m)^//   - index (.*?): `)

// keptDefault matches a line, after the one that says so, on a default they leave out.
var keptDefault = regexp.MustCompile(`(?m)^//   - (.*?): `)

// generatedSources are the schemas for a target: those of TestGrammar, one with every Go
// type, those of other tools, and some of the generated shapes and worlds.
func generatedSources(tg, second *target) []genSource {
	var out []genSource
	for _, c := range grammarCases {
		if !c.refusedBy(&tg.traits) {
			out = append(out, modelSource(c.name, c.model))
		}
	}
	out = append(out, modelSource("scalars", peopleOf[gScalars]()), modelSource("key types", peopleOf[gParts](), peopleOf[gUUIDKey](), peopleOf[gNarrowKey]()))
	out = append(out, otherTools[tg.traits.name]...)
	first, count := envInt("LITEORM_RANDOM_SEED", 1), envInt("LITEORM_RANDOM_SEEDS", 3)
	for seed := first; seed < first+count; seed++ {
		out = append(out, worldModelSource(tg, second, uint64(seed)), shapeModelSource(seed%len(shapes)))
	}
	return out
}

// TestGeneratedModels generates a model of each table of generatedSources with gen.FromDB and
// compiles them, in a second run of this test with one more file. There, orm.Diff of a model
// and its table is empty, but for the indexes that the comment of the model names, which are
// those of a source's kept. Reading
// every row and saving it changes no value, and a row is found by its values. And a new table
// of the model has the types, the simple defaults and the indexes of the original in the database's catalog.
// The variables are those of TestRandom.
func TestGeneratedModels(t *testing.T) {
	if len(generatedModels) > 0 {
		checkGenerated(t)
		return
	}
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("there is no go command to compile the models with")
	}
	ctx := context.Background()
	var models []gen.Model
	var list strings.Builder
	second := targets(t)
	for i, tg := range targets(t) {
		db, err := tg.open(ctx, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for _, src := range generatedSources(tg, second[i]) {
			if err := wipe(ctx, db, &tg.traits); err != nil {
				t.Fatal(err)
			}
			if _, err := src.create(ctx, db); err != nil {
				if !errors.Is(err, errors.ErrUnsupported) {
					t.Errorf("%s, %s: %v", tg.traits.name, src.name, err)
				}
				continue
			}
			tables, err := orm.IntrospectTables(ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			tables = slices.DeleteFunc(tables, func(t string) bool { return t == "zz_log" })
			source := func(ms []gen.Model) string {
				var b bytes.Buffer
				if err := gen.WriteModels(&b, "random_test", ms...); err != nil {
					t.Errorf("%s, %s: %v", tg.traits.name, src.name, err)
				}
				return b.String()
			}
			got, err := gen.FromDB(ctx, db, tables...)
			if err != nil {
				t.Errorf("%s, %s: %v", tg.traits.name, src.name, err)
				continue
			}
			again, err := gen.FromDB(ctx, db, tables...)
			if err != nil || source(got) != source(again) {
				t.Errorf("%s, %s: a second run wrote something else: %v", tg.traits.name, src.name, err)
			}
			if os.Getenv("LITEORM_RANDOM_KEEP") != "" {
				t.Logf("%s, %s:\n%s", tg.traits.name, src.name, source(got))
			}
			for _, m := range got {
				var kept []string
				for _, k := range keptIndex.FindAllStringSubmatch(source([]gen.Model{m}), -1) {
					kept = append(kept, k[1])
				}
				var defaults []string
				if _, list, ok := strings.Cut(source([]gen.Model{m}), "The tags leave out the defaults of these columns:\n"); ok {
					for _, k := range keptDefault.FindAllStringSubmatch(list, -1) {
						defaults = append(defaults, k[1])
					}
				}
				m.GoName = fmt.Sprintf("Generated%03d", len(models))
				models = append(models, m)
				fmt.Fprintf(&list, "\t\t{%q, %q, %#v, %#v, generatedOf[%s]()},\n", tg.traits.name, src.name, kept, defaults, m.GoName)
			}
		}
		_ = wipe(ctx, db, &tg.traits)
	}
	var b bytes.Buffer
	if err := gen.WriteModels(&b, "random_test", models...); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(&b, "\nfunc init() {\n\tgeneratedModels = []generatedModel{\n%s\t}\n}\n", list.String())
	dir := t.TempDir()
	file, overlay := filepath.Join(dir, "models.go"), filepath.Join(dir, "overlay.json")
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	replace, err := json.Marshal(map[string]map[string]string{"Replace": {filepath.Join(here, "zz_generated_models_test.go"): file}})
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{file: b.Bytes(), overlay: replace} {
		if err := os.WriteFile(name, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(ctx, goTool, "test", "-count=1", "-v", "-overlay="+overlay, "-run", "^TestGeneratedModels$", ".")
	out, err := cmd.CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte("--- PASS: TestGeneratedModels")) {
		t.Errorf("%d generated models: %v\n%s", len(models), err, out)
	} else if testing.Verbose() {
		t.Logf("%d generated models\n%s", len(models), out)
	}
}

func checkGenerated(t *testing.T) {
	ctx := context.Background()
	second := targets(t)
	for i, tg := range targets(t) {
		db, err := tg.open(ctx, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for _, src := range generatedSources(tg, second[i]) {
			models := slices.DeleteFunc(slices.Clone(generatedModels), func(m generatedModel) bool { return m.backend != tg.traits.name || m.source != src.name })
			if len(models) == 0 {
				continue
			}
			t.Run(tg.traits.name+"/"+src.name, func(t *testing.T) { src.check(ctx, t, db, &tg.traits, models) })
		}
	}
}

func (src genSource) check(ctx context.Context, t *testing.T, db *liteorm.DB, tr *traits, models []generatedModel) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	look := func() catalog {
		t.Helper()
		c, err := readCatalog(ctx, db, tr)
		must(err)
		return c
	}
	must(wipe(ctx, db, tr))
	keys, err := src.create(ctx, db)
	must(err)
	original := look()
	before, err := readRows(ctx, db, original, keys)
	must(err)
	rows := map[string]any{}
	var kept []string
	for _, m := range models {
		table := m.model.table()
		kept = append(kept, m.kept...)
		ch, err := m.model.diff(ctx, db)
		ch.RemovedIndexes = slices.DeleteFunc(ch.RemovedIndexes, func(x orm.IndexInfo) bool { return slices.Contains(m.kept, x.Name) })
		if err != nil || !ch.Empty() {
			t.Errorf("%s: Diff: %s, %v", table, summary(ch), err)
		}
		if rows[table], err = m.model.save(ctx, db, src.stamped); err != nil {
			t.Errorf("%s: %v", table, err)
		}
		if err := m.model.find(ctx, db, src.unfound); err != nil {
			t.Errorf("%s: %v", table, err)
		}
	}
	slices.Sort(kept)
	if want := slices.Sorted(slices.Values(src.kept)); !slices.Equal(kept, want) {
		t.Errorf("the comments name the indexes %q, want %q", kept, want)
	}
	after, err := readRows(ctx, db, original, keys)
	must(err)
	delete(before, "zz_log") // the triggers of strangers write to it
	if err := before.lost(after, nil, func(table, col string) bool { return slices.Contains(src.stamped, table+"."+col) }); err != nil {
		t.Errorf("after saving every row: %v", err)
	}
	must(wipe(ctx, db, tr))
	unused := slices.Clone(src.differs)
	for _, m := range models {
		table := m.model.table()
		if err := m.model.sync(ctx, db); err != nil {
			t.Errorf("a new %s: %v", table, err)
			continue
		}
		if ch, err := m.model.diff(ctx, db); err != nil || !ch.Empty() {
			t.Errorf("a new %s: Diff: %s, %v", table, summary(ch), err)
		}
		if rows[table] != nil {
			if err := m.model.copy(ctx, db, rows[table]); err != nil {
				t.Errorf("%s: %v", table, err)
			}
		}
		for _, d := range original.typesAndIndexes(table, tr, m.defaults).difference(look().typesAndIndexes(table, tr, nil)) {
			if i := slices.IndexFunc(src.differs, func(s string) bool { return strings.Contains(d, s) }); i >= 0 {
				unused = slices.DeleteFunc(unused, func(s string) bool { return s == src.differs[i] })
				continue
			}
			t.Errorf("the original and a new table: %s", d)
		}
	}
	if len(unused) > 0 {
		t.Errorf("no difference between the original and a new table has %q", unused)
	}
}
