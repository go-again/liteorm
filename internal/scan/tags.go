package scan

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"net"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"time"

	"liteorm.org/dialect"
)

// ColumnInfo is the column identity liteorm derives from a struct field's tags.
type ColumnInfo struct {
	Name  string
	PK    bool
	Auto  bool
	Asked bool // Auto is set by an option, and not only by the type of a key
	Skip  bool
	Codec string         // a field codec name (from `codec:`/`serializer:`), empty for none
	Zone  *time.Location // the zone of a time column's wall clocks (from `tz:`), nil for none; ResolveModelColumn sets it
}

// ResolveColumn derives a field's column identity from its tags, in precedence
// db > orm > gorm. A field whose tags give no column name gets the default name
// for its Go name under the process-wide naming strategy — except a field that
// itself carries a gorm tag, which always gets GORM's name, as GORM would have
// created it, even when an orm or db tag with an empty name sits beside it
// (`orm:",notnull" gorm:"not null"`). The rule is per field: an untagged field
// stays on the active strategy even when other fields of its model carry gorm
// tags. Shared by the scanner and the orm schema builder so both front-ends
// agree on column identity — a gorm-annotated model works in `query` and `orm`
// alike.
//
// A db tag takes only pk, autoincrement, noauto and codec: after the column
// name; ResolveColumn rejects any other option.
//
// The first token of an orm tag is the column name. ResolveColumn rejects one
// that is an option instead — a bare flag such as `orm:"pk,autoincrement"`, or a
// key:value such as `orm:"type:text"` — since that would silently name the
// column "pk" or "type:text". A column genuinely named like a flag is written
// `orm:"column:pk"`.
func ResolveColumn(sf reflect.StructField) (ColumnInfo, error) {
	n := ActiveNaming()
	kind, tag := columnTag(sf)
	switch kind {
	case TagDB, TagORM:
		return listColumn(sf, n, kind, tag)
	case TagGorm:
		g := gormOptions(tag)
		if gormSkip(g) {
			return ColumnInfo{Skip: true}, nil
		}
		delete(g.opts, OptNoAuto) // an orm and db option; in a gorm tag it means nothing
		return finalize(sf, GormNaming, g.value(OptColumn), g), nil
	}
	return finalize(sf, n, "", tagOptions{}), nil
}

// ResolveModelColumn is ResolveColumn for a field sf of the struct type model, whose
// column has the name prefix embedPrefix there, applying the one rule that looks beyond the
// field: a field that is a key only because its column is named id (no tag option makes it
// one) is no key when another column of model is a key through a gorm primaryKey, which is
// how gorm reads such a model (its id field stays an ordinary column). Beside a key an orm
// or db tag declares, the id column stays part of a composite key. In a struct embedded with
// a prefix the column isn't named id after all, and it is no key beside any other one.
//
// A field whose type not every backend stores is an *UnstorableError, returned
// with the column's identity.
func ResolveModelColumn(model reflect.Type, sf reflect.StructField, embedPrefix string) (ColumnInfo, error) {
	ci, err := ResolveColumn(sf)
	if err != nil || ci.Skip {
		return ci, err
	}
	if ci.Zone, err = columnZone(sf); err != nil {
		return ci, err
	}
	if ci.Codec == "" && unstorable(sf.Type) {
		return ci, &UnstorableError{Field: sf.Name, Type: sf.Type}
	}
	if !ci.PK {
		return ci, nil
	}
	_, opts := columnOptions(sf)
	if opts.has(OptPK) || !keyedBesideName(model, embedPrefix != "") {
		return ci, nil
	}
	ci.PK = false
	ci.Auto = opts.on(OptAutoIncrement)
	return ci, nil
}

// valueStructs are the standard library's struct types that hold one value and
// implement neither sql.Scanner nor driver.Valuer, but that some driver binds and
// scans by itself. A field of one is a column on every backend, never an
// association; a backend stores it when its dialect is a
// dialect.NativeTypeMapper that maps it.
var valueStructs = map[reflect.Type]struct {
	zeroIsNull bool // the zero value stands for NULL
}{
	reflect.TypeFor[netip.Addr]():   {zeroIsNull: true},
	reflect.TypeFor[netip.Prefix](): {zeroIsNull: true},
	reflect.TypeFor[net.IPNet]():    {},
}

// UnstorableError reports a model field with no codec that not every backend
// stores as it is: a map or a plain struct, which none does; a slice or a
// fixed-size array, which one with native array columns does; or a type of
// valueStructs, or a slice or array of one, which one whose driver knows the type
// does. StoredOn tells for a backend.
type UnstorableError struct {
	Field string
	Type  reflect.Type
}

func (e *UnstorableError) Error() string {
	elem := elemType(e.Type)
	_, value := valueStructs[elem]
	var column string
	switch {
	case value:
		column = "a native column for " + elem.String()
	case e.nativeArray():
		column = "a native array column"
		if t := derefType(e.Type); t.Kind() == reflect.Array && t.Elem().Kind() == reflect.Uint8 {
			column = "a native array or uuid column"
		}
	case plainStruct(elem):
		return fmt.Sprintf("field %s: its tag makes it a column, but %s is neither a sql.Scanner nor a driver.Valuer, so a column cannot hold a %s; store it through a codec, such as codec:json, use a type of the driver's that scans the column, drop the column name and options if the field is an association, or skip the field with \"-\"", e.Field, elem, e.Type)
	default:
		return fmt.Sprintf("field %s: a column cannot hold a %s; store it through a codec, such as codec:json, or skip the field with \"-\"", e.Field, e.Type)
	}
	return fmt.Sprintf("field %s: only %s (Postgres) can hold a %s; elsewhere store it through a codec, such as codec:json, or skip the field with \"-\"", e.Field, column, e.Type)
}

// SomeBackend reports whether there can be a backend that stores the field as it
// is. When there is none the model is unusable everywhere.
func (e *UnstorableError) SomeBackend() bool {
	_, value := valueStructs[elemType(e.Type)]
	return value || e.nativeArray()
}

// StoredOn reports whether d's backend stores the field as it is. A nil d is a
// backend with no column types of its own.
func (e *UnstorableError) StoredOn(d dialect.Dialect) bool {
	if d == nil {
		return false
	}
	if _, ok := NativeColumnType(d, e.Type); ok {
		return true
	}
	return e.nativeArray() && d.Features().Has(dialect.FeatArray)
}

// nativeArray reports whether a backend with native array columns stores the
// field as it is: a slice or a fixed-size array, which the driver binds and scans
// as an array, and one of 16 bytes as a uuid. An array of structs is not one,
// unless they convert themselves: whether the driver can convert the elements
// depends on their type.
func (e *UnstorableError) nativeArray() bool {
	k := derefType(e.Type).Kind()
	return (k == reflect.Slice || k == reflect.Array) && !plainStruct(elemType(e.Type))
}

// NativeColumnType returns the column type d has of its own for t, a type of
// valueStructs, one that holds it through pointers, slices and arrays, or a slice or
// array that is no type of every backend. ok is false for any other type, and when d
// has none for t.
func NativeColumnType(d dialect.Dialect, t reflect.Type) (columnType string, ok bool) {
	if _, value := valueStructs[elemType(t)]; !value && !unstorable(t) {
		return "", false
	}
	m, ok := d.(dialect.NativeTypeMapper)
	if !ok {
		return "", false
	}
	return m.NativeColumnType(t)
}

// NeedsColumnType reports whether the driver of d may store a field of type t, a slice or an
// array, but only in a column whose type its tag has to name.
func NeedsColumnType(d dialect.Dialect, t reflect.Type) bool {
	if !unstorable(t) {
		return false
	}
	_, ok := NativeColumnType(d, t)
	return !ok
}

// elemType returns the type t holds through any number of pointers, slices and
// arrays, or t itself. A type that converts itself ends the descent.
func elemType(t reflect.Type) reflect.Type {
	for !implementsScannerOrValuer(t) && (t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array) {
		t = t.Elem()
	}
	return t
}

// plainStruct reports whether t is a struct that does not convert itself to or
// from a column value and that database/sql does not convert either: not
// time.Time, a sql.Scanner or a driver.Valuer.
func plainStruct(t reflect.Type) bool {
	return t.Kind() == reflect.Struct && t != timeType && !implementsScannerOrValuer(t)
}

// unstorable reports whether a column of Go type t, itself or through pointers,
// needs a codec on some backend: a map, a struct other than time.Time, a slice
// other than one of bytes, or a fixed-size array, which database/sql doesn't take
// even when it is one of bytes. A type that implements sql.Scanner or
// driver.Valuer converts itself. A struct, or a slice of them, only gets here when
// it is a column: IsRelationField tells it from an association.
func unstorable(t reflect.Type) bool {
	if implementsScannerOrValuer(t) {
		return false
	}
	if t = derefType(t); implementsScannerOrValuer(t) {
		return false
	}
	switch t.Kind() {
	case reflect.Map, reflect.Array:
		return true
	case reflect.Struct:
		return t != timeType
	case reflect.Slice:
		return t.Elem().Kind() != reflect.Uint8
	}
	return false
}

// columnOptions returns the tag that decides sf's column (see columnTag) and
// its options by canonical key; a db or orm tag's column name is not one.
func columnOptions(sf reflect.StructField) (TagKind, tagOptions) {
	kind, tag := columnTag(sf)
	switch kind {
	case TagDB, TagORM:
		_, rest := ParseList(tag)
		return kind, lastOptions(kind, rest)
	case TagGorm:
		return kind, gormOptions(tag)
	}
	return kind, tagOptions{}
}

// keyedBesideName reports whether a column of the struct type model, its flattened embeds
// included, is a key that takes the place of one that is a key only by its name: one through
// a gorm primaryKey, and for a name with an embed's prefix, any through a tag and one named
// id without a prefix.
func keyedBesideName(model reflect.Type, prefixed bool) bool {
	hidden := ShadowedIn(model)
	var walk func(t reflect.Type, index []int, embedPrefix string, around []reflect.Type) bool
	walk = func(t reflect.Type, index []int, embedPrefix string, around []reflect.Type) bool {
		if t.Kind() != reflect.Struct || slices.Contains(around, t) {
			return false
		}
		around = append(around, t)
		for i := range t.NumField() {
			sf := t.Field(i)
			if !Flattened(sf) {
				continue
			}
			at := append(slices.Clone(index), i)
			if p, emb := EmbeddedInfo(sf); emb {
				if walk(derefType(sf.Type), at, embedPrefix+p, around) {
					return true
				}
				continue
			}
			if IsRelationField(sf) || hidden.Has(at) {
				continue
			}
			kind, opts := columnOptions(sf)
			if kind == TagGorm && !gormSkip(opts) && opts.on(OptPK) {
				return true
			}
			if !prefixed || !opts.has(OptPK) && embedPrefix != "" {
				continue
			}
			if ci, err := ResolveColumn(sf); err == nil && ci.PK {
				return true
			}
		}
		return false
	}
	return walk(model, nil, "", nil)
}

// listColumn resolves the comma-separated db or orm tag of sf.
func listColumn(sf reflect.StructField, n Naming, kind TagKind, tag string) (ColumnInfo, error) {
	name, rest := ParseList(tag)
	if name == ColumnSkip {
		return ColumnInfo{Skip: true}, nil
	}
	opts := lastOptions(kind, rest)
	var err error
	if kind == TagDB {
		err = checkDBOptions(sf, rest)
	} else {
		name, err = ormColumnName(sf, n, tag, name, opts)
	}
	if err != nil {
		return ColumnInfo{}, err
	}
	n, name = gormFallback(sf, n, name)
	return finalize(sf, n, name, opts), nil
}

// dbOptions are the canonical keys the db tag takes after the column name.
var dbOptions = map[OptKey]bool{OptPK: true, OptAutoIncrement: true, OptNoAuto: true, OptCodec: true}

// checkDBOptions rejects a db tag option other than pk, autoincrement, noauto
// and codec: (in any accepted spelling), naming the field and the option. An
// empty option, as from a trailing comma, is ignored.
func checkDBOptions(sf reflect.StructField, opts []string) error {
	for _, o := range ParseOptions(opts) {
		if !dbOptions[o.Key] {
			return fmt.Errorf("field %s: unknown db tag option %q (the db tag takes pk, autoincrement, noauto and codec:; schema options go in an orm tag)", sf.Name, o.Raw)
		}
	}
	return nil
}

// gormSkip reports whether parsed gorm options skip the field entirely: `-`
// and `-:all` do. `-:migration` keeps the field as a column AutoMigrate leaves
// alone, and, as in GORM, an ignore value GORM doesn't define, an empty one
// included, leaves the field as it is.
func gormSkip(g tagOptions) bool {
	ig, ok := ParseGormIgnore(g.value(OptIgnore))
	return g.has(OptIgnore) && ok && ig == GormIgnoreField
}

// gormFallback completes a column name an orm or db tag left empty: a field
// that also carries a gorm tag gets the gorm tag's column, else GORM's name for
// the field, because GORM created that column. Otherwise name and n are
// returned unchanged.
func gormFallback(sf reflect.StructField, n Naming, name string) (Naming, string) {
	if name != "" {
		return n, name
	}
	tag, ok := TagGorm.Lookup(sf)
	if !ok {
		return n, name
	}
	return GormNaming, gormOptions(tag).value(OptColumn)
}

// ormColumnName returns the explicit column name an orm tag gives (empty for
// none), from its first token or a column: option, rejecting a first token that
// is an option rather than a name.
func ormColumnName(sf reflect.StructField, n Naming, tag, first string, opts tagOptions) (string, error) {
	if k, v, ok := strings.Cut(first, ":"); ok {
		if OptionKey(k) != OptColumn {
			return "", fmt.Errorf("field %s: the first orm tag token is the column name; did you mean orm:%q?", sf.Name, n.Column(sf.Name)+","+tag)
		}
		first = strings.TrimSpace(v)
		if first == "" {
			return "", fmt.Errorf("field %s: orm tag option column: needs a name", sf.Name)
		}
	} else if IsFlagOption(first) {
		return "", fmt.Errorf("field %s: the first orm tag token is the column name; did you mean orm:%q? (for a column named %q, write orm:%q)",
			sf.Name, n.Column(sf.Name)+","+tag, first, "column:"+tag)
	}
	if opts.has(OptColumn) {
		col := opts.value(OptColumn)
		if first != "" {
			return "", fmt.Errorf("field %s: orm tag names the column twice (%q and column:%s)", sf.Name, first, col)
		}
		if col == "" {
			return "", fmt.Errorf("field %s: orm tag option column: needs a name", sf.Name)
		}
		return col, nil
	}
	return first, nil
}

// finalize completes a column's identity from its explicit name (empty for the
// default under n) and its tag's options. A column named id is a primary key,
// and an integer key without a codec is auto-increment, unless a flag says otherwise.
func finalize(sf reflect.StructField, n Naming, name string, opts tagOptions) ColumnInfo {
	if name == "" {
		name = n.Column(sf.Name)
	}
	pk := name == "id"
	if opts.has(OptPK) {
		pk = opts.on(OptPK)
	}
	asked := opts.on(OptAutoIncrement)
	auto := pk && !opts.on(OptNoAuto) && opts.value(OptCodec) == "" && isIntKind(derefType(sf.Type).Kind())
	if opts.has(OptAutoIncrement) {
		auto = asked
	}
	return ColumnInfo{Name: name, PK: pk, Auto: auto, Asked: asked, Codec: opts.value(OptCodec)}
}

// GormCheck splits a gorm check: value into its constraint name and
// expression. A first comma-separated part of ASCII letters, digits, '_' and
// '-' followed by more is the name (check:positive,price > 0); an empty first
// part leaves the rest as the expression (check:,price > 0); otherwise the whole
// value is the expression, commas and all.
func GormCheck(v string) (name, expr string) {
	first, rest, ok := strings.Cut(v, ",")
	switch {
	case !ok:
		return "", v
	case first == "":
		return "", rest
	case isCheckName(first):
		return first, rest
	}
	return "", v
}

func isCheckName(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool {
		return r != '_' && r != '-' && (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z')
	})
}

// Access is a column's read and write permissions: whether reads fill the
// field, and whether Create and Update write it.
type Access struct {
	Read, Create, Update bool
}

// FieldAccess resolves sf's permissions from its orm tag, else its gorm tag.
// gorm's -> makes the field read-only (->:false also unreadable); <- grants
// create and update again, and <-:<v> grants only those of create and update
// whose name v contains (<-:false grants neither). The orm tag's readonly
// drops both writes and writeonly drops reads; it reads -> and <- as gorm does.
func FieldAccess(sf reflect.StructField) Access {
	kind, tag := LookupTag(sf)
	switch kind {
	case TagORM:
		_, rest := ParseList(tag)
		a := gormAccess(rest)
		opts := lastOptions(kind, rest)
		if opts.on(OptReadOnly) {
			a.Create, a.Update = false, false
		}
		if opts.on(OptWriteOnly) {
			a.Read = false
		}
		return a
	case TagGorm:
		return GormAccess(tag)
	}
	return Access{Read: true, Create: true, Update: true}
}

// GormAccess resolves the permissions a gorm tag's -> and <- entries give.
func GormAccess(tag string) Access {
	return gormAccess(SplitGormTag(tag))
}

// gormAccess applies the -> and <- entries among entries, in gorm's order: ->
// first, then <-. A bare <- grants both writes.
func gormAccess(entries []string) Access {
	var read, write *Option
	for _, o := range ParseOptions(entries) {
		switch o.Key {
		case OptReadPerm:
			read = &o
		case OptWritePerm:
			write = &o
		}
	}
	a := Access{Read: true, Create: true, Update: true}
	if read != nil {
		a.Create, a.Update = false, false
		a.Read = !strings.EqualFold(read.Value, "false")
	}
	if write != nil {
		a.Create = !write.HasValue || strings.Contains(write.Value, "create")
		a.Update = !write.HasValue || strings.Contains(write.Value, "update")
	}
	return a
}

// Flattened reports whether a struct walk descends into sf: an exported
// field, or an anonymous embed of an unexported struct type that is flattened
// (see EmbeddedInfo), whose exported fields are promoted and reachable through
// it. A pointer to an unexported struct type is not: reflect cannot allocate
// it, so it stays out.
func Flattened(sf reflect.StructField) bool {
	if sf.IsExported() {
		return true
	}
	if !sf.Anonymous || sf.Type.Kind() != reflect.Struct {
		return false
	}
	_, emb := EmbeddedInfo(sf)
	return emb
}

var (
	scannerType = reflect.TypeFor[sql.Scanner]()
	valuerType  = reflect.TypeFor[driver.Valuer]()
)

// skipped reports whether sf's tags skip it entirely, under the precedence
// ResolveColumn uses: `db:"-"`, `orm:"-"`, gorm `-` or `-:all`.
func skipped(sf reflect.StructField) bool {
	kind, tag := columnTag(sf)
	switch kind {
	case TagDB, TagORM:
		first, _ := ParseList(tag)
		return first == ColumnSkip
	case TagGorm:
		return gormSkip(gormOptions(tag))
	}
	return false
}

// hasCodec reports whether sf's tags name a field codec, under the precedence
// ResolveColumn uses. Every orm tag token is read, so a codec misplaced in the
// column-name position still makes the field a column, whose tag
// ResolveColumn then rejects.
func hasCodec(sf reflect.StructField) bool {
	kind, tag := columnTag(sf)
	switch kind {
	case TagDB:
		_, rest := ParseList(tag)
		return lastOptions(kind, rest).value(OptCodec) != ""
	case TagORM:
		return lastOptions(kind, kind.Split(tag)).value(OptCodec) != ""
	case TagGorm:
		return gormOptions(tag).value(OptCodec) != ""
	}
	return false
}

// relationOptions are the canonical keys only an association's tag carries.
var relationOptions = map[OptKey]bool{
	OptFK: true, OptReferences: true, OptM2M: true, OptJoinFK: true, OptJoinRef: true,
	OptPolymorphic: true, OptPolymorphicID: true, OptPolymorphicType: true,
	OptPolymorphicValue: true, OptConstraint: true, OptOnDelete: true, OptOnUpdate: true,
}

// columnOnlyOptions are the canonical keys only a column's tag carries. The keys
// in neither set say nothing about which of the two a field is: the embed options
// flatten a struct, and the permissions and nomigrate apply to an association in
// GORM too, which keeps writes or its constraint off it.
var columnOnlyOptions = map[OptKey]bool{
	OptColumn: true, OptPK: true, OptAutoIncrement: true, OptNoAuto: true,
	OptNotNull: true, OptUnique: true, OptUniqueIndex: true, OptIndex: true,
	OptSoftDelete: true, OptDefault: true, OptOmitZero: true, OptType: true, OptSize: true,
	OptCheck: true, OptCodec: true, OptAutoCreateTime: true, OptAutoUpdateTime: true, OptTZ: true,
}

// declaresRelation reports whether sf's orm tag, else its gorm tag, has a
// relation option.
func declaresRelation(sf reflect.StructField) bool {
	kind, tag := LookupTag(sf)
	return slices.ContainsFunc(ParseOptions(kind.Split(tag)), func(o Option) bool { return relationOptions[o.Key] })
}

// declaresColumn reports whether sf's tags describe a column: they name one, or
// have an option only a column takes, in the tag that decides the column's
// identity (see columnTag) or in the one that describes its schema (see
// LookupTag).
func declaresColumn(sf reflect.StructField) bool {
	idKind, idTag := columnTag(sf)
	kind, tag := LookupTag(sf)
	return namesColumn(sf) || hasColumnOption(idKind, idTag) || hasColumnOption(kind, tag)
}

// hasColumnOption reports whether a tag has an option only a column takes. A flag
// that is off and an option without the value it needs count as absent. Every
// token of an orm tag is read, so an option misplaced in the column-name position
// counts, and ResolveColumn then rejects the tag.
func hasColumnOption(kind TagKind, tag string) bool {
	for key, o := range lastOptions(kind, kind.Split(tag)).opts {
		if columnOnlyOptions[key] && (flagOptions[key] && kind.Flag(o) || !flagOptions[key] && o.Value != "") {
			return true
		}
	}
	return false
}

// namesColumn reports whether sf's tags name a column, under the precedence
// ResolveColumn uses: `db:"at"`, `orm:"at,…"`, `orm:"column:at"`,
// `gorm:"column:at"`. An orm tag token in the column-name position that is an
// option names no column.
func namesColumn(sf reflect.StructField) bool {
	kind, tag := columnTag(sf)
	name, rest := ParseList(tag)
	switch kind {
	case TagORM:
		if k, _, ok := strings.Cut(name, ":"); ok && OptionKey(k) == OptColumn {
			name, rest = "", kind.Split(tag)
		} else if ok || IsFlagOption(name) {
			name = ""
		}
		if name == "" {
			name = lastOptions(kind, rest).value(OptColumn)
		}
	case TagGorm:
		name = ""
	}
	_, name = gormFallback(sf, ActiveNaming(), name)
	return name != ""
}

// structBase returns the struct type a field holds through pointers and slices,
// or nil when it holds none, or is a scalar struct itself: time.Time, or a type
// implementing sql.Scanner or driver.Valuer. An element that implements one of
// them ends the descent.
func structBase(ft reflect.Type, throughSlices bool) reflect.Type {
	if implementsScannerOrValuer(ft) {
		return nil
	}
	base := ft
	for base.Kind() == reflect.Pointer || (throughSlices && base.Kind() == reflect.Slice) {
		if base = base.Elem(); implementsScannerOrValuer(base) {
			break
		}
	}
	if base.Kind() != reflect.Struct || base == timeType {
		return nil
	}
	return base
}

// IsRelationField reports whether a struct field is an association rather than a
// column: a struct, a pointer to one or a slice of them, whose struct type stands
// for a row, not for one value as time.Time, a sql.Scanner, a driver.Valuer and
// the types of valueStructs do. The tag can decide otherwise (see
// RelationFromTags): a relation option (fk:, m2m:, …) makes the field an
// association, also a slice of a type that converts itself, and without one a
// column name, or an option only a column takes (notnull, type:, …), makes it a
// column. A field that names a codec is a column whatever its type and options,
// and a skipped field is neither. The scanner skips associations; the orm schema
// treats them as relations.
func IsRelationField(sf reflect.StructField) bool {
	base := structBase(sf.Type, true)
	if base == nil {
		return false
	}
	if relation, decided := RelationFromTags(sf.Tag); decided {
		return relation
	}
	_, value := valueStructs[base]
	return !value && !implementsScannerOrValuer(base)
}

// RelationFromTags reports what the db, orm and gorm tags of a field that holds
// a struct say about whether it is an association: decided is false when they
// leave it to the field's type. A skip or a codec makes the field no
// association; a relation option makes it one; failing that, a column name or an
// option only a column takes makes it a column. IsRelationField applies it to a
// field whose type holds a struct; the gorm porter applies it to a field it reads
// from source.
func RelationFromTags(tag reflect.StructTag) (relation, decided bool) {
	sf := reflect.StructField{Tag: tag}
	switch {
	case skipped(sf), hasCodec(sf):
		return false, true
	case declaresRelation(sf):
		return true, true
	case declaresColumn(sf):
		return false, true
	}
	return false, false
}

// EmbeddedInfo reports whether a struct field should be flattened into the
// parent (an anonymous struct embed, or a named struct tagged `embedded`), and
// the column prefix to apply (`embeddedprefix:` or its alias `prefix:` in an orm
// tag, gorm's `embeddedPrefix`). The prefix applies to an anonymous embed as
// well. A named struct without the tag is a relation or a column, not an embed; an
// anonymous one with no embed option is a column when its type is one of
// valueStructs, or its tag makes it one (see IsRelationField); a skipped field
// (`-`) and a field that names a codec are never flattened.
func EmbeddedInfo(sf reflect.StructField) (prefix string, embedded bool) {
	base := structBase(sf.Type, false)
	if base == nil || skipped(sf) || hasCodec(sf) {
		return "", false
	}
	var orm, gorm tagOptions
	if tag, ok := TagORM.Lookup(sf); ok {
		orm = lastOptions(TagORM, TagORM.Split(tag))
	}
	if tag, ok := TagGorm.Lookup(sf); ok {
		gorm = gormOptions(tag)
	}
	if !orm.has(OptEmbedded) && !gorm.has(OptEmbedded) {
		if !sf.Anonymous {
			return "", false
		}
		_, value := valueStructs[base]
		prefixed := orm.has(OptEmbeddedPrefix) || gorm.has(OptEmbeddedPrefix)
		if !prefixed && (value || declaresColumn(sf) && !declaresRelation(sf)) {
			return "", false
		}
	}
	if orm.has(OptEmbeddedPrefix) {
		return orm.value(OptEmbeddedPrefix), true
	}
	return gorm.value(OptEmbeddedPrefix), true
}

func implementsScannerOrValuer(ft reflect.Type) bool {
	pt := reflect.PointerTo(ft)
	return ft.Implements(scannerType) || pt.Implements(scannerType) ||
		ft.Implements(valuerType) || pt.Implements(valuerType)
}
