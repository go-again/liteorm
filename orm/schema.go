// Package orm is liteorm's declarative front-end: convention + struct-tag driven
// models over the SAME core (Conn, Tx, dialect, scanner) as the explicit `query`
// front-end, so a value fetched via one feeds the other on the same transaction.
// Its design is generics-first (typed handles, no any-typed destinations; the
// reflection a model needs is computed once per type and cached, so the hot path
// reuses a ready scan plan), value-oriented (immutable handles, not shared
// mutable state), and explicit (no lazy loading, explicit soft-delete scopes,
// hard errors instead of silent guesses). Models may be annotated with native
// `orm:"..."` tags or `gorm:"..."` tags — both lower into the same schema.
package orm

import (
	"cmp"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	liteorm "liteorm.org"
	"liteorm.org/codec"
	"liteorm.org/dialect"
	"liteorm.org/internal/goclass"
	"liteorm.org/internal/scan"
)

// RelKind is the kind of an association.
type RelKind int

const (
	// RelHasMany: the FK lives on the target (e.g. User.Orders []Order, order.user_id).
	RelHasMany RelKind = iota
	// RelBelongsTo: the FK lives on the owner (e.g. User.Company Company, user.company_id).
	RelBelongsTo
	// RelManyToMany: a junction table links owner and target (e.g. User.Roles []Role
	// via user_roles(user_id, role_id)).
	RelManyToMany
	// RelHasOne: a single target whose FK lives on the target (e.g. User.Profile
	// *Profile, profile.user_id). Same shape as has-many but to-one — loaded by the
	// same query direction and assigned as one value.
	RelHasOne
)

// relKindNames are the kinds' tokens, indexed by kind.
var relKindNames = []string{"has-many", "belongs-to", "many-to-many", "has-one"}

// String returns the kind's token: "has-many", "belongs-to", "many-to-many" or
// "has-one"; a value outside the set renders as "RelKind(n)".
func (k RelKind) String() string {
	if k >= 0 && int(k) < len(relKindNames) {
		return relKindNames[k]
	}
	return "RelKind(" + strconv.Itoa(int(k)) + ")"
}

// ToMany reports whether a relation of kind k holds many targets (has-many and
// many-to-many, a slice field) rather than one (belongs-to and has-one).
func (k RelKind) ToMany() bool { return k == RelHasMany || k == RelManyToMany }

// Field is a scalar column in a model schema.
type Field struct {
	GoName        string // the Go field name
	Column        string // the column name
	Index         []int  // the field's index path in the model struct, through embeds (reflect.Value.FieldByIndex)
	PrimaryKey    bool   // the column is (part of) the primary key
	AutoIncrement bool   // the database assigns the column's value on insert
	NotNull       bool   // the column is NOT NULL
	Unique        bool   // the column alone carries a unique index (see Schema.Indexes)
	HasIndex      bool   // the column is part of a non-unique index (see Schema.Indexes)
	IndexName     string // name of the first non-unique index the column is part of
	HasDefault    bool   // the column declares a default (Default), if only as default:(-)
	Default       string // the column default's SQL, when HasDefault
	// OmitZero: an insert whose value for the field is the zero value stores the
	// column's default instead, and the field gets it. It is the omitzero option of
	// an orm tag, and what a default in a gorm tag means unless the tag has
	// omitzero:false. On the auto-increment primary key it needs no default: the
	// database assigns the key when the field is zero, and an insert writes a key
	// that is set. A key without a db, orm or gorm tag has it when another column of
	// the model has a gorm tag, and an auto-increment column that is only a part of the
	// key, or outside it, always. It is never set on any other column without a default.
	OmitZero   bool
	SoftDelete bool   // the column is the model's soft-delete timestamp: a soft_delete option, or a gorm.DeletedAt
	AutoCreate bool   // set to now() on Create when zero (autocreatetime)
	AutoUpdate bool   // set to now() on Create when zero, and on Update, soft Delete and Restore (autoupdatetime)
	Check      string // CHECK constraint expression, if any
	// Readable, Creatable, Updatable and Writable are the field's read and write
	// permissions (orm "readonly"/"writeonly", gorm "->"/"<-"). Reads leave a field
	// that is not Readable at its zero value; filters on it stay valid. Creatable:
	// inserts (Create, CreateInBatches, Upsert, UpsertInBatches, the insert of
	// Save and FirstOrCreate) write it; Updatable: updates write it. Writable is
	// Creatable || Updatable. CreateColumns also leaves out an auto-increment key
	// without OmitZero, and UpdateColumns every primary-key column, whatever these say.
	Readable    bool
	Creatable   bool
	Updatable   bool
	Writable    bool
	Size        int               // length of a text or binary column ("size:"); 0 is the dialect's default, negative ("size:max") is no limit
	NoMigrate   bool              // a column AutoMigrate, Diff and GenerateMigration never create, alter or report (orm "nomigrate" / gorm "-:migration")
	Codec       string            // field codec name (orm/gorm "codec:"/"serializer:"), empty for none
	createUnit  scan.AutoTimeUnit // the unit an integer AutoCreate field is stamped in
	updateUnit  scan.AutoTimeUnit // the unit an integer AutoUpdate field is stamped in
	sqlType     string            // explicit type override (orm/gorm "type:"), else dialect-derived
	typeNamed   bool              // the Go type names the column type (dialect.ColumnTyper), and no option overrides it
	longText    bool              // the column holds text of any length, unless a key or an index needs a limit (see unboundText)
	goType      reflect.Type      // the Go field's type
	dialField   dialect.Field
	indexDecls  []indexDecl // index memberships from the tag, grouped by resolveIndexes
	zeroDefault zeroDefault // the parsed Default, when OmitZero
	omitZeroSet bool        // an orm tag gives an auto-increment key omitzero and no default
	gormTag     bool        // the options come from a gorm tag
	untagged    bool        // the field has no db, orm or gorm tag
	autoAsked   bool        // AutoIncrement is set by an option, and not only by the type of a key
	embeddedID  bool        // the ID of a struct embedded with a prefix, which is no key of the model
	idxErr      error       // an index tag that can't be honoured, surfaced by resolveIndexes
}

// Relation is an association. For has-many/belongs-to, OwnerKey/TargetKey are the
// join columns and eager loading runs one batched
// "SELECT <read columns> FROM target WHERE TargetKey IN (ownerKeys)", selecting
// the target's columns as its Repo reads do. For many-to-many, JoinTable links
// OwnerKey<-OwnerFK and TargetFK->TargetKey, loaded in one JOIN query.
type Relation struct {
	GoName    string       // the relation field's Go name
	Kind      RelKind      // has-many, belongs-to, many-to-many or has-one
	Target    reflect.Type // the target model's struct type
	OwnerKey  string       // the owner's join column
	TargetKey string       // the target's join column
	Index     []int        // the relation field's index path in the owner struct

	// Constraint: the relation's tag asks for a FOREIGN KEY constraint (`constraint:fk`, or an
	// action), which AutoMigrate gives the table it creates: the owner's for a belongs-to, the
	// target's for a has-many or has-one, the join table for a many-to-many.
	Constraint bool
	OnDelete   ForeignKeyAction // what the constraint does when the referenced row is deleted
	OnUpdate   ForeignKeyAction // what the constraint does when the referenced key changes

	// many-to-many only:
	JoinTable string
	OwnerFK   string // column on JoinTable referencing OwnerKey
	TargetFK  string // column on JoinTable referencing TargetKey

	// polymorphic has-many / has-one only: the target also carries a type column
	// (PolymorphicType) constrained to PolymorphicValue, so one table can be owned
	// by several owner types. TargetKey is then the owner-id column. Empty for a
	// non-polymorphic relation.
	PolymorphicType  string // the target's owner-type column
	PolymorphicValue string // the value PolymorphicType holds for this owner

	// byType: a belongs-to whose OwnerKey is named after the target's type, not after
	// the field (see checkSharedKeys).
	byType bool
	// unconstrained: the tag has `constraint:-`, which keeps WithForeignKeys off the relation.
	unconstrained bool
	// constraintName is the name a gorm tag gives the constraint, used under GormNaming.
	constraintName string
}

// Schema is a model's resolved metadata. The value returned by SchemaOf /
// SchemaOfType is shared and process-cached: read it for introspection (column
// names, LOB options, …), but do not mutate it — that aliases the cache and is
// unsupported. To change LOB chunk size / compression per database, pass
// AutoMigrate's WithLOBChunkSize / WithLOBCompression options instead.
type Schema struct {
	Type       reflect.Type         // the model's struct type
	Table      string               // the table name
	Fields     []*Field             // the scalar columns, in declaration order through embeds
	PKs        []*Field             // the primary-key columns, in declaration order (composite = >1)
	PK         *Field               // the single PK when there is exactly one; nil for a composite key
	SoftDelete *Field               // the soft-delete column; nil for a model without one
	Relations  map[string]*Relation // the associations, by Go field name
	// SearchIndexes are the model's full-text / vector sidecars, collected from
	// `vector`/`fts` struct tags and the optional SearchIndexes method. Empty for
	// a model with no search indexes.
	SearchIndexes []SearchIndex
	// LOBFields are the model's large-object columns (fields of type orm.LOB),
	// each backed by an out-of-band content store. Empty for a model with none.
	LOBFields []LOBField
	// Indexes are the model's secondary indexes, resolved from the field tags:
	// unique indexes first, then non-unique ones, then the index soft delete
	// implies on its column.
	Indexes []Index

	// generatedPart is the field of a composite key that the database generates when an
	// insert doesn't set it, or nil.
	generatedPart *Field

	// counters are the auto-increment fields that are only a part of the key, or outside it.
	// An insert writes one that is set, and leaves it to the database otherwise.
	counters []*Field
	// relations are the associations of Relations in declaration order.
	relations []*Relation
	// unstorable are the fields that only some backends store as they are; see
	// storableOn.
	unstorable []*scan.UnstorableError
	// hiddenSoftDeletes are the columns that hidden fields make soft-delete columns.
	hiddenSoftDeletes []string
}

// storableOn returns the error that makes s unusable on sess's backend: no table to
// name, or a field with no codec whose type the backend has no column for, such as a
// slice where there are no native array columns.
func (s *Schema) storableOn(sess liteorm.Session) error {
	if s.Table == "" {
		return fmt.Errorf("orm: model %v has no table name: declare it as a named type, or have its TableName method return one", s.Type)
	}
	for _, ue := range s.unstorable {
		if !ue.StoredOn(sess.Dialect()) {
			return fmt.Errorf("orm: model %s: %w", s.Type.Name(), ue)
		}
	}
	return nil
}

// generatedKey returns the field of the primary key that the database generates, or nil.
func (s *Schema) generatedKey() *Field {
	if s.PK != nil && s.PK.AutoIncrement {
		return s.PK
	}
	return s.generatedPart
}

// CreateColumns returns the columns an insert writes: every writable field that
// is no auto-increment key and not update-only. An auto-increment column with OmitZero is
// among them, since an insert writes it when it is set. Read-only fields (orm
// "readonly", gorm "->" or "<-:false") and gorm update-only fields ("<-:update") are
// left out.
func (s *Schema) CreateColumns() []string {
	return s.writeColumns(func(f *Field) bool { return f.Creatable && (!f.AutoIncrement || f.OmitZero) })
}

// UpdateColumns returns the columns an update writes: every writable field that
// is not a primary key and not create-only. Read-only fields
// (orm "readonly", gorm "->" or "<-:false") and gorm create-only fields
// ("<-:create") are left out. An auto-increment column is among them; an update of a whole
// model leaves it as it is when its field isn't set, and always on SQL Server, which
// refuses to change it.
func (s *Schema) UpdateColumns() []string {
	return s.writeColumns(func(f *Field) bool { return !f.PrimaryKey && f.Updatable })
}

// writeColumns returns the writable columns whose field satisfies keep, in
// declaration order.
func (s *Schema) writeColumns(keep func(*Field) bool) []string {
	var out []string
	for _, f := range s.Fields {
		if f.Writable && keep(f) {
			out = append(out, f.Column)
		}
	}
	return out
}

// schemaCache holds each type's resolved schema, derived under the current
// naming configuration.
var schemaCache scan.GenCache[reflect.Type, schemaResult]

type schemaResult struct {
	s   *Schema
	err error
}

// SchemaOf returns the resolved schema for T, building and caching it once.
func SchemaOf[T any]() (*Schema, error) {
	return schemaOf(reflect.TypeFor[T]())
}

// SchemaOfType resolves the schema for a model whose type is only known at
// runtime — for tools that hold models as reflect.Type or interface{} (schema
// browsers, generic admin UIs) rather than a type parameter. Pointer types are
// dereferenced to their struct element, so SchemaOfType(reflect.TypeOf(User{}))
// and SchemaOf[User]() return the identical cached *Schema. It errors if t does
// not resolve to a struct.
func SchemaOfType(t reflect.Type) (*Schema, error) {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Kind() != reflect.Struct {
		return nil, fmt.Errorf("orm: SchemaOfType requires a struct type, got %v", t)
	}
	return schemaOf(t)
}

// schemaOf returns t's schema from the cache, building it on a miss. A failed
// build is not cached: an error such as an unregistered codec clears once the
// codec is registered, and a schema built before then would type its column
// without the codec.
func schemaOf(t reflect.Type) (*Schema, error) {
	r := schemaCache.GetIf(t, func() (schemaResult, bool) {
		s, err := buildSchema(t)
		return schemaResult{s, err}, err == nil
	})
	return r.s, r.err
}

func buildSchema(t reflect.Type) (*Schema, error) {
	if t.Kind() != reflect.Struct {
		return nil, fmt.Errorf("orm: model type %v is not a struct", t)
	}
	s := &Schema{Type: t, Table: tableName(t), Relations: map[string]*Relation{}, hiddenSoftDeletes: scan.HiddenSoftDeletes(t)}
	if err := walkColumns(t, nil, "", s); err != nil {
		return nil, err
	}
	if err := validateCodecs(s); err != nil {
		return nil, err
	}
	if err := resolveIndexes(s); err != nil {
		return nil, err
	}
	if len(s.PKs) == 1 {
		s.PK = s.PKs[0] // the single-PK convenience; composite keys leave it nil
		if s.PK.untagged && s.PK.AutoIncrement && slices.ContainsFunc(s.Fields, func(f *Field) bool { return f.gormTag }) {
			s.PK.OmitZero = true // a model written for gorm, which writes a key that is set
		}
	} else if len(s.PKs) > 1 {
		// The parts of a composite key are caller-assigned: the bare-`int64`-PK convention
		// marks them auto, which is undone here. One whose tag asks for it is generated
		// when it isn't set.
		for _, pk := range s.PKs {
			if pk.autoAsked {
				s.generatedPart = cmp.Or(s.generatedPart, pk)
				s.counters = append(s.counters, pk)
				continue
			}
			if pk.AutoIncrement && pk.OmitZero {
				if pk.omitZeroSet {
					return nil, fmt.Errorf("orm: model %s: field %s: omitzero needs a default: on part of a composite key", t.Name(), pk.GoName)
				}
				pk.OmitZero = false
			}
			pk.AutoIncrement = false
			pk.dialField.AutoIncrement = false
		}
	}
	for _, f := range s.Fields {
		if f.AutoIncrement && !f.PrimaryKey {
			s.counters = append(s.counters, f)
		}
	}
	for _, f := range s.counters {
		f.OmitZero, f.zeroDefault = true, zeroDefault{}
	}
	if err := walkRelations(t, nil, s); err != nil {
		return nil, err
	}
	if err := checkSharedKeys(s); err != nil {
		return nil, err
	}
	unboundText(s)
	ix, err := resolveSearchIndexes(t, s)
	if err != nil {
		return nil, err
	}
	s.SearchIndexes = ix
	if err := resolveLOBFields(t, s); err != nil {
		return nil, err
	}
	return s, nil
}

// unboundText takes the limit off the text columns of s whose fields give no size but hold
// text of any length: what a codec or a type's Value makes of a value. A key, a column of an
// index and one that refers to a key keep it, since the servers that size text index no
// column without a limit.
func unboundText(s *Schema) {
	keyed := map[string]bool{}
	for _, f := range s.PKs {
		keyed[f.Column] = true
	}
	for _, ix := range s.Indexes {
		for _, c := range ix.Columns {
			keyed[c] = true
		}
	}
	for _, rel := range s.Relations {
		keyed[rel.OwnerKey] = true
	}
	for _, f := range s.Fields {
		if f.longText && !keyed[f.Column] {
			f.dialField.Size = -1
		}
	}
}

// walkColumns adds t's scalar columns to s, stopping at the first misshaped
// column tag. A field of an embedded struct that a less nested one hides (see
// scan.Shadowed) is not a column.
func walkColumns(t reflect.Type, prefix []int, colPrefix string, s *Schema) error {
	for i := range t.NumField() {
		sf := t.Field(i)
		if !scan.Flattened(sf) {
			continue
		}
		ft := sf.Type
		idx := append(slices.Clone(prefix), i)
		if ep, emb := scan.EmbeddedInfo(sf); emb {
			if err := checkOptions(s, sf, false); err != nil {
				return err
			}
			et := ft
			for et.Kind() == reflect.Pointer {
				et = et.Elem()
			}
			if err := walkColumns(et, idx, colPrefix+ep, s); err != nil {
				return err
			}
			continue
		}
		if scan.IsRelationField(sf) || scan.ShadowedIn(s.Type).Has(idx) {
			continue
		}
		ci, err := scan.ResolveModelColumn(s.Type, sf, colPrefix)
		if ue, ok := errors.AsType[*scan.UnstorableError](err); ok && ue.SomeBackend() {
			s.unstorable = append(s.unstorable, ue)
			err = nil
		}
		if err != nil {
			return fmt.Errorf("orm: model %s: %w", s.Type.Name(), err)
		}
		if ci.Skip {
			continue
		}
		if err := addColumn(sf, idx, colPrefix, ci, s); err != nil {
			return err
		}
	}
	return nil
}

// checkOptions rejects an orm tag option LiteORM does not know, naming the
// model, field and option. A column field's first token is its name; every
// token of an embed's or relation's tag is an option. Gorm tags are not
// checked: they carry many options LiteORM does not model.
func checkOptions(s *Schema, sf reflect.StructField, column bool) error {
	kind, tag := scan.LookupTag(sf)
	if kind != scan.TagORM {
		return nil
	}
	opts := kind.Split(tag)
	if column {
		opts = opts[1:]
	}
	for _, o := range scan.ParseOptions(opts) {
		k := o.Raw
		if column && scan.IsConstraintOption(o.Key) {
			return fmt.Errorf("orm: model %s: field %s: the orm tag option %q belongs on the relation field, not on the column", s.Type.Name(), sf.Name, k)
		}
		if scan.IsOption(k) {
			continue
		}
		hint := ""
		if strings.ContainsAny(k, " ()<>=!'\"") {
			hint = " (the orm tag splits on commas: a check:, default: or type: value containing one needs the gorm tag)"
		}
		return fmt.Errorf("orm: model %s: field %s: unknown orm tag option %q%s", s.Type.Name(), sf.Name, k, hint)
	}
	return nil
}

func addColumn(sf reflect.StructField, idx []int, colPrefix string, ci scan.ColumnInfo, s *Schema) error {
	m, err := readFieldMeta(sf)
	if err != nil {
		return fmt.Errorf("orm: model %s: %w", s.Type.Name(), err)
	}
	if m.indexErr == nil {
		if err := checkOptions(s, sf, true); err != nil {
			return err
		}
	}
	if err := resolveAutoTimes(sf, &m); err != nil {
		return fmt.Errorf("orm: model %s: %w", s.Type.Name(), err)
	}
	col := colPrefix + ci.Name
	if err := resolveSoftDelete(s, sf, col, ci, &m); err != nil {
		return err
	}
	if m.noMigrate {
		var clash string
		switch {
		case ci.PK:
			clash = "is a primary key"
		case m.softDelete:
			clash = "is the soft-delete column"
		case len(m.indexes) > 0:
			clash = "declares an index"
		}
		if clash != "" {
			return fmt.Errorf("orm: model %s: field %s is nomigrate and %s, which AutoMigrate would have to build on a column it never creates", s.Type.Name(), sf.Name, clash)
		}
	}
	for _, prev := range s.Fields {
		if strings.EqualFold(prev.Column, col) {
			return fmt.Errorf("orm: model %s: fields %s and %s both map to column %q; give one a distinct column name", s.Type.Name(), fieldPath(s.Type, prev.Index), fieldPath(s.Type, idx), col)
		}
	}
	notNull := (m.notNull || ci.PK) && !m.softDelete
	goType := scan.ColumnGoType(sf.Type)
	if ci.Auto && goclass.Of(scan.GoTypeName(sf.Type)).Integer() {
		goType = scan.GoTypeName(sf.Type) // the database counts the keys, whatever Value makes of them
	}
	named := m.typeOverride == "" && ci.Codec == "" && scan.NamesColumnType(sf.Type)
	// A codec stores its encoded representation, so the column type follows the
	// codec's storage kind (TEXT/BLOB/INTEGER), not the Go field's type — unless
	// an explicit `type:` override is given. An unknown codec is caught by
	// validateCodecs after the walk.
	if ci.Codec != "" && m.typeOverride == "" {
		if c, ok := codec.Get(ci.Codec); ok {
			goType = codecGoType(codec.StorageKindOf(c))
		}
	}
	longText := m.size == 0 && m.typeOverride == "" && goclass.Of(goType) == goclass.Text && (ci.Codec != "" || scan.StoresLongText(sf.Type))
	if g, ok := scan.GenericTypeName(m.typeOverride, goType); ok {
		goType, m.typeOverride = g, ""
	}
	if m.gormTag && goType == "string" {
		m.def = gormTextDefault(m.def)
	}
	f := &Field{
		GoName: sf.Name, Column: col, Index: idx,
		PrimaryKey: ci.PK, AutoIncrement: ci.Auto, NotNull: notNull,
		HasDefault: m.hasDef, Default: m.def, SoftDelete: m.softDelete,
		AutoCreate: m.autoCreate.on, AutoUpdate: m.autoUpdate.on, Check: m.check,
		createUnit: m.autoCreate.unit, updateUnit: m.autoUpdate.unit,
		Readable: m.access.Read, Creatable: m.access.Create, Updatable: m.access.Update,
		Writable: m.access.Create || m.access.Update, Size: m.size,
		NoMigrate:  m.noMigrate,
		Codec:      ci.Codec,
		sqlType:    m.typeOverride,
		typeNamed:  named,
		longText:   longText,
		goType:     sf.Type,
		indexDecls: m.indexes,
		idxErr:     m.indexErr,
		gormTag:    m.gormTag,
		untagged:   untagged(sf),
		autoAsked:  ci.Asked,
		embeddedID: colPrefix != "" && ci.Name == "id" && !ci.PK,
		dialField: dialect.Field{
			Name: col, GoType: goType, PrimaryKey: ci.PK,
			AutoIncrement: ci.Auto, Nullable: !notNull, Size: m.size, NoZone: ci.Zone != nil,
		},
	}
	switch {
	case !m.omitZero:
	case f.AutoIncrement && f.PrimaryKey:
		f.OmitZero, f.omitZeroSet = true, !m.gormTag && strings.TrimSpace(m.def) == "" // zeroDefault stays defaultExpr: the server's to assign
	case strings.TrimSpace(m.def) != "":
		if !f.AutoIncrement {
			f.OmitZero, f.zeroDefault = true, parseZeroDefault(f)
		}
	case !m.gormTag && !f.embeddedID: // the option of an embedded ID is for the struct's own table
		return fmt.Errorf("orm: model %s: field %s: omitzero needs a default: to store for a zero value, or an auto-increment primary key", s.Type.Name(), sf.Name)
	}
	s.Fields = append(s.Fields, f)
	if f.PrimaryKey {
		s.PKs = append(s.PKs, f)
	}
	if f.SoftDelete {
		if s.SoftDelete != nil {
			return fmt.Errorf("orm: model %s: fields %s and %s are both soft-delete columns; turn one off with soft_delete:false", s.Type.Name(), fieldPath(s.Type, s.SoftDelete.Index), fieldPath(s.Type, idx))
		}
		s.SoftDelete = f
	}
	return nil
}

// gormTextDefault returns the default v of a text column's gorm tag in the form an orm
// tag gives it. GORM takes a value with parentheses in it for an expression, where the
// orm tag needs parentheses around it.
func gormTextDefault(v string) string {
	t := strings.TrimSpace(v)
	if strings.Contains(t, "(") && strings.Contains(t, ")") && t[0] != '(' && t[0] != '\'' {
		return "(" + t + ")"
	}
	return v
}

// untagged reports whether sf has none of the tags that describe a column.
func untagged(sf reflect.StructField) bool {
	_, db := scan.TagDB.Lookup(sf)
	kind, _ := scan.LookupTag(sf)
	return !db && kind == ""
}

// fieldPath names the field at index in t by its Go path through any embedded
// structs, such as "Base.Name".
func fieldPath(t reflect.Type, index []int) string {
	names := make([]string, len(index))
	for i, x := range index {
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		f := t.Field(x)
		names[i], t = f.Name, f.Type
	}
	return strings.Join(names, ".")
}

// walkRelations adds t's associations to s, descending into embedded structs.
// A relation promoted from an embed belongs to the model, so its keys are
// inferred against the model type (s.Type): its name and its full column set.
func walkRelations(t reflect.Type, prefix []int, s *Schema) error {
	for i := range t.NumField() {
		sf := t.Field(i)
		if !scan.Flattened(sf) {
			continue
		}
		ft := sf.Type
		idx := append(slices.Clone(prefix), i)
		if _, emb := scan.EmbeddedInfo(sf); emb {
			et := ft
			for et.Kind() == reflect.Pointer {
				et = et.Elem()
			}
			if err := walkRelations(et, idx, s); err != nil {
				return err
			}
			continue
		}
		if !scan.IsRelationField(sf) || scan.ShadowedIn(s.Type).Has(idx) {
			continue
		}
		if err := checkOptions(s, sf, false); err != nil {
			return err
		}
		rel, err := inferRelation(s.Type, sf, idx, s)
		if err != nil {
			return err
		}
		if err := checkKeyCodecs(s, rel); err != nil {
			return err
		}
		s.relations = append(s.relations, rel)
		if other := s.Relations[sf.Name]; other != nil {
			switch c := cmp.Compare(nesting(s.Type, idx), nesting(s.Type, other.Index)); {
			case c == 0:
				return fmt.Errorf("orm: model %s: relations %s and %s have one name, by which a relation is found; declare them on %s under two names, each with its fk:, and tag the embedded field \"-\"",
					s.Type.Name(), fieldPath(s.Type, other.Index), fieldPath(s.Type, idx), s.Type.Name())
			case c > 0:
				continue
			}
		}
		s.Relations[sf.Name] = rel
	}
	return nil
}

// nesting ranks the field of t at index by how near its bare name is to t: by its depth, and
// after every field that Go promotes for one in a named embed, which needs a path.
func nesting(t reflect.Type, index []int) int {
	for i := 1; i < len(index); i++ {
		if !t.FieldByIndex(index[:i]).Anonymous {
			return len(index) + 1<<16
		}
	}
	return len(index)
}

func tableName(t reflect.Type) string { return scan.TableNameOf(t) }

type fieldMeta struct {
	notNull, softDelete, hasDef, noMigrate bool
	softDeleteSet                          bool // the tag gives soft_delete, on or off
	omitZero, gormTag                      bool
	autoCreate, autoUpdate                 autoTime
	access                                 scan.Access
	def, typeOverride, check, zeroValue    string
	size                                   int
	indexes                                []indexDecl
	indexErr                               error
}

// autoTime is a field's autocreatetime or autoupdatetime option.
type autoTime struct {
	on   bool
	set  bool              // the tag gives the option, on or off
	unit scan.AutoTimeUnit // the unit an integer field is stamped in
	opt  string            // the option as written when it names a unit, else ""
}

// columnOptions returns the options of a column field's orm tag, else of its
// gorm tag, and which of the two it read. Note: the orm tag is comma-separated,
// so a value containing a comma (e.g. a multi-part `check:`/`default:`
// expression) is truncated — use the semicolon-separated gorm tag form for such
// values.
func columnOptions(sf reflect.StructField) (scan.TagKind, []scan.Option) {
	kind, tag := scan.LookupTag(sf)
	entries := kind.Split(tag)
	if kind == scan.TagORM {
		entries = entries[1:] // the column name
	}
	return kind, scan.ParseOptions(entries)
}

// sizeMax is the size option value, in any letter case, for text with no length limit.
const sizeMax = "max"

// readFieldMeta lowers a column field's tag options into a fieldMeta; a later
// repeat of an option overrides an earlier one. A malformed value is an error
// without the model, which the caller adds; a malformed index option is
// deferred to indexErr.
func readFieldMeta(sf reflect.StructField) (fieldMeta, error) {
	m := fieldMeta{access: scan.FieldAccess(sf)}
	kind, opts := columnOptions(sf)
	m.gormTag = kind == scan.TagGorm
	m.omitZero = m.gormTag
	for _, o := range opts {
		switch o.Key {
		case scan.OptNotNull:
			m.notNull = kind.Flag(o)
		case scan.OptSoftDelete:
			m.softDelete, m.softDeleteSet = kind.Flag(o), true
		case scan.OptDefault:
			m.hasDef, m.def = true, o.Value
		case scan.OptOmitZero:
			m.omitZero = kind.Flag(o)
		case scan.OptType:
			m.typeOverride = o.Value
		case scan.OptSize:
			if strings.EqualFold(o.Value, sizeMax) {
				m.size = -1
				continue
			}
			n, err := strconv.Atoi(o.Value)
			if err != nil {
				return m, fmt.Errorf("field %s: size %q is not an integer or max", sf.Name, o.Value)
			}
			m.size = n
		case scan.OptAutoCreateTime, scan.OptAutoUpdateTime:
			on, unit, named, err := scan.ParseAutoTime(kind, o)
			if err != nil {
				return m, fmt.Errorf("field %s: %s: %w", sf.Name, o, err)
			}
			at := autoTime{on: on, set: true, unit: unit}
			if on && named {
				at.opt = o.String()
			}
			if o.Key == scan.OptAutoCreateTime {
				m.autoCreate = at
			} else {
				m.autoUpdate = at
			}
		case scan.OptCheck:
			m.check = o.Value
			if kind == scan.TagGorm {
				// gorm's check:<name>,<expr>; the CHECK is declared unnamed.
				_, m.check = scan.GormCheck(o.Value)
			}
		case optZeroValue:
			m.zeroValue = o.Value
		case scan.OptNoMigrate:
			m.noMigrate = kind.Flag(o)
		case scan.OptIgnore:
			if ig, _ := scan.ParseGormIgnore(o.Value); ig == scan.GormIgnoreMigration {
				m.noMigrate = true
			}
		}
	}
	m.indexes, m.indexErr = fieldIndexDecls(sf)
	return m, nil
}

// stampKind is how a field holds an autocreatetime or autoupdatetime stamp.
type stampKind uint8

const (
	stampNone stampKind = iota // the field can't hold one
	stampTime                  // the time itself
	stampInt                   // the Unix time, in a unit
)

// stampKindOf returns how a field of type t holds a stamp: a time type, also one of the
// model's own (see scan.HoldsTime), an integer or a pointer to one, or neither.
func stampKindOf(t reflect.Type) stampKind {
	if scan.HoldsTime(t) {
		return stampTime
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return stampInt
	}
	return stampNone
}

// autoTimeByName are the field names stamped under GormNaming without an
// autocreatetime or autoupdatetime option: CreatedAt on create, UpdatedAt on
// create and update.
const (
	createdAtField = "CreatedAt"
	updatedAtField = "UpdatedAt"
)

// resolveAutoTimes settles m's stamps for sf. Under GormNaming an untagged
// CreatedAt or UpdatedAt field of a time (see scan.StampedByName) or integer type is
// stamped by name; an autocreatetime or autoupdatetime option, on or off, decides
// instead. A stamp needs a time or integer field, a unit needs an integer one, and the
// integer must hold the Unix time in its unit: 32 bits for seconds, 64 for milliseconds
// and nanoseconds.
func resolveAutoTimes(sf reflect.StructField, m *fieldMeta) error {
	kind := stampKindOf(sf.Type)
	if (kind == stampInt || scan.StampedByName(sf.Type)) && scan.ActiveNaming() == scan.GormNaming {
		if sf.Name == createdAtField && !m.autoCreate.set {
			m.autoCreate.on = true
		}
		if sf.Name == updatedAtField && !m.autoUpdate.set {
			m.autoUpdate.on = true
		}
	}
	for _, at := range []struct {
		autoTime
		key scan.OptKey
	}{{m.autoCreate, scan.OptAutoCreateTime}, {m.autoUpdate, scan.OptAutoUpdateTime}} {
		if !at.on {
			continue
		}
		switch kind {
		case stampNone:
			return fmt.Errorf("field %s: %s needs a time or integer field, not %s", sf.Name, at.key, sf.Type)
		case stampTime:
			if at.opt != "" {
				return fmt.Errorf("field %s: %s: a unit applies to an integer field; a %s field stores the time itself", sf.Name, at.opt, sf.Type)
			}
		case stampInt:
			t := sf.Type
			if t.Kind() == reflect.Pointer {
				t = t.Elem()
			}
			need := 64
			if at.unit == scan.AutoTimeSeconds {
				need = 32
			}
			if t.Bits() < need {
				return fmt.Errorf("field %s: %s: a %s field can't hold the Unix time in %s; use a %d-bit integer", sf.Name, at.key, sf.Type, at.unit, need)
			}
		}
	}
	return nil
}

// validateCodecs fails schema build (and so AutoMigrate) loudly when a field
// names a codec that is not registered — naming the field — rather than silently
// storing the raw Go value, or when a primary key has a codec by which no row could
// be found again: one that doesn't say it is deterministic. So does a field of a type the
// codec says it can't store. A key the database
// generates can't have one at all. A key that isn't a primary key, such as a foreign
// key, is checked when a statement compares it.
func validateCodecs(s *Schema) error {
	for _, f := range s.Fields {
		if f.Codec == "" {
			continue
		}
		c, ok := codec.Get(f.Codec)
		switch {
		case !ok:
			return fmt.Errorf("orm: field %s.%s names codec %q, which is not registered (register it during init, before AutoMigrate)", s.Table, f.GoName, f.Codec)
		case !f.PrimaryKey:
		case !codec.IsDeterministic(c):
			return fmt.Errorf("orm: field %s.%s is a primary key, and codec %q doesn't say that it always stores a value the same way, so no row could be found by its key: implement codec.Deterministic if it does", s.Table, f.GoName, f.Codec)
		case f.AutoIncrement:
			return fmt.Errorf("orm: field %s.%s is an auto-increment key and cannot use codec %q: the database makes the key, not the codec", s.Table, f.GoName, f.Codec)
		}
		if tc, ok := c.(interface{ CheckType(t reflect.Type) error }); ok {
			if err := tc.CheckType(f.goType); err != nil {
				return fmt.Errorf("orm: field %s.%s: %w", s.Table, f.GoName, err)
			}
		}
	}
	return nil
}

// codecGoType maps a codec's storage kind to the canonical Go-type token the
// dialect maps to a column type, so a codec'd column migrates as TEXT/BLOB/INTEGER.
func codecGoType(k codec.StorageKind) string {
	switch k {
	case codec.StoreBlob:
		return "[]byte"
	case codec.StoreInteger:
		return "int64"
	default:
		return "string"
	}
}
