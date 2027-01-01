package scan

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// OptKey is the canonical key of a tag option (see OptionKey). The orm and gorm
// tags spell some keys differently; each spelling maps onto one OptKey.
type OptKey string

// The tag option keys the orm and query front-ends understand, in canonical
// spelling: column options, then relation options. OptionKey maps every
// accepted spelling (orm and gorm forms, any case) onto one of these, so each
// parser switches on a single registry instead of its own list of aliases.
const (
	OptColumn         OptKey = "column"
	OptPK             OptKey = "pk"
	OptAutoIncrement  OptKey = "autoincrement"
	OptNoAuto         OptKey = "noauto"
	OptNotNull        OptKey = "notnull"
	OptUnique         OptKey = "unique"
	OptUniqueIndex    OptKey = "uniqueindex"
	OptIndex          OptKey = "index"
	OptSoftDelete     OptKey = "softdelete"
	OptDefault        OptKey = "default"
	OptOmitZero       OptKey = "omitzero" // an insert stores the default for a zero value
	OptType           OptKey = "type"
	OptSize           OptKey = "size"
	optPrecision      OptKey = "precision" // of a gorm tag alone (see GormPrecision), as is scale
	optScale          OptKey = "scale"
	OptCheck          OptKey = "check"
	OptTZ             OptKey = "tz" // the zone a time column without one holds its times in
	OptCodec          OptKey = "codec"
	OptAutoCreateTime OptKey = "autocreatetime"
	OptAutoUpdateTime OptKey = "autoupdatetime"
	OptReadOnly       OptKey = "readonly"
	OptWriteOnly      OptKey = "writeonly"
	OptEmbedded       OptKey = "embedded"
	OptEmbeddedPrefix OptKey = "embeddedprefix"
	OptNoMigrate      OptKey = "nomigrate" // a column AutoMigrate never creates, alters or reports
	OptReadPerm       OptKey = "->"        // gorm read permission (->:false = write-only)
	OptWritePerm      OptKey = "<-"        // gorm write permission (<-:false = read-only)

	OptFK               OptKey = "fk"
	OptReferences       OptKey = "references"
	OptM2M              OptKey = "m2m"
	OptJoinFK           OptKey = "joinfk"
	OptJoinRef          OptKey = "joinref"
	OptPolymorphic      OptKey = "polymorphic"
	OptPolymorphicID    OptKey = "polymorphicid"
	OptPolymorphicType  OptKey = "polymorphictype"
	OptPolymorphicValue OptKey = "polymorphicvalue"
	OptConstraint       OptKey = "constraint"
	OptOnDelete         OptKey = "ondelete" // orm tag only; a gorm tag says it in constraint:
	OptOnUpdate         OptKey = "onupdate" // likewise

	// OptBelongsTo is a gorm key, with any value but an empty one: GORM then looks for a
	// belongs-to before a has-one. The orm tag has no such option, since a belongs-to
	// comes first there.
	OptBelongsTo OptKey = "belongsto"

	// OptIgnore is the gorm ignore key: `-` and `-:all` skip the field,
	// `-:migration` keeps it as a column AutoMigrate leaves alone, and any
	// other value, an empty one included, leaves the field as it is (see
	// ParseGormIgnore). The orm and db tags skip a field with a `-` column name
	// instead, so OptIgnore is not an orm tag option.
	OptIgnore OptKey = "-"
)

// GormSerializer is GORM's spelling of the codec option. In a gorm tag, a
// value it gives wins over a codec: value wherever the two appear.
const GormSerializer = "serializer"

// optionAliases maps alternate spellings GORM reads onto canonical option keys.
var optionAliases = map[string]OptKey{
	"primarykey":   OptPK,
	"primary_key":  OptPK,
	"not null":     OptNotNull,
	"soft_delete":  OptSoftDelete,
	GormSerializer: OptCodec,

	"foreignkey":     OptFK,
	"many2many":      OptM2M,
	"joinforeignkey": OptJoinFK,
	"joinreferences": OptJoinRef,
}

// ormAliases maps the short spellings only the orm tag accepts onto canonical
// option keys, which GORM spells in full.
var ormAliases = map[string]OptKey{
	"auto":   OptAutoIncrement,
	"embed":  OptEmbedded,
	"prefix": OptEmbeddedPrefix,
	"ref":    OptReferences,
	"poly":   OptPolymorphic,
}

// ormShortKeys are the canonical keys whose spelling GORM does not read: it
// spells them primaryKey, foreignKey, many2many, joinForeignKey and
// joinReferences.
var ormShortKeys = map[OptKey]bool{
	OptPK: true, OptFK: true, OptM2M: true, OptJoinFK: true, OptJoinRef: true,
}

// flagOptions are the canonical keys that are meaningful on their own, with no
// value. A bare one in the column-name position of an orm tag is a mistake (the
// author meant it as an option), so tag resolution rejects it there. Options
// that need a value (type, default, size, check, codec, column, …) are absent: a
// bare "type" is a legitimate column name.
var flagOptions = map[OptKey]bool{
	OptPK: true, OptAutoIncrement: true, OptNoAuto: true, OptNotNull: true,
	OptUnique: true, OptUniqueIndex: true, OptIndex: true, OptSoftDelete: true,
	OptAutoCreateTime: true, OptAutoUpdateTime: true, OptReadOnly: true,
	OptWriteOnly: true, OptEmbedded: true, OptNoMigrate: true, OptOmitZero: true,
}

// knownOptions is every canonical key the orm tag accepts.
var knownOptions = map[OptKey]bool{
	OptColumn: true, OptPK: true, OptAutoIncrement: true, OptNoAuto: true,
	OptNotNull: true, OptUnique: true, OptUniqueIndex: true, OptIndex: true,
	OptSoftDelete: true, OptDefault: true, OptOmitZero: true, OptType: true, OptSize: true,
	OptCheck: true, OptCodec: true, OptAutoCreateTime: true, OptAutoUpdateTime: true,
	OptReadOnly: true, OptWriteOnly: true, OptEmbedded: true, OptEmbeddedPrefix: true,
	OptNoMigrate: true, OptReadPerm: true, OptWritePerm: true, OptTZ: true,

	OptFK: true, OptReferences: true, OptM2M: true, OptJoinFK: true, OptJoinRef: true,
	OptPolymorphic: true, OptPolymorphicID: true, OptPolymorphicType: true,
	OptPolymorphicValue: true, OptConstraint: true, OptOnDelete: true, OptOnUpdate: true,
}

// ConstraintActionNames are the settings of a constraint: option, as they are written, by the
// orm tag option that says the same.
var ConstraintActionNames = map[OptKey]string{OptOnDelete: "ondelete", OptOnUpdate: "onupdate"}

// IsConstraintOption reports whether key says something of a relation's foreign key constraint.
func IsConstraintOption(key OptKey) bool {
	return key == OptConstraint || ConstraintActionNames[key] != ""
}

// ConstraintActions reads the settings in the value of a constraint: option: the actions of
// `OnUpdate:CASCADE,OnDelete:SET NULL`, in any letter case, by the orm tag option that says the
// same. The last of a repeated one counts. A first part without a colon is the constraint's
// name (see ConstraintName), or any word that asks for the constraint, and is skipped.
func ConstraintActions(value string) (map[OptKey]string, error) {
	out := map[OptKey]string{}
	for i, part := range strings.Split(value, ",") {
		k, v, ok := strings.Cut(part, ":")
		key := OptKey(strings.ToLower(strings.TrimSpace(k)))
		switch {
		case ok && ConstraintActionNames[key] != "":
			out[key] = strings.TrimSpace(v)
		case i > 0 && strings.TrimSpace(part) != "" || ok:
			return nil, fmt.Errorf("constraint: has the unknown setting %q; it knows OnDelete and OnUpdate", strings.TrimSpace(part))
		}
	}
	return out, nil
}

// constraintName matches the names a gorm tag can give a constraint.
var constraintName = regexp.MustCompile(`^[\w-]+$`)

// ConstraintName returns the name that the value of a constraint: option gives the
// constraint: what stands before the first comma, as in `fk_user,OnDelete:CASCADE`, when it
// has letters, digits, `_` and `-` only. A value without a comma gives none.
func ConstraintName(value string) string {
	if name, _, ok := strings.Cut(value, ","); ok && constraintName.MatchString(name) {
		return name
	}
	return ""
}

// OptionKey normalizes a raw option key (trimmed, lower-cased, alias-resolved)
// to its canonical spelling. An unknown key is returned trimmed and lower-cased.
func OptionKey(raw string) OptKey {
	k := strings.ToLower(strings.TrimSpace(raw))
	if c, ok := optionAliases[k]; ok {
		return c
	}
	if c, ok := ormAliases[k]; ok {
		return c
	}
	return OptKey(k)
}

// IsORMShorthand reports whether raw, in any case, is a spelling only the orm
// tag accepts for a key GORM spells in full: pk, auto, embed, prefix, fk, ref,
// m2m, joinfk, joinref and poly. GORM ignores such a spelling in a gorm tag.
func IsORMShorthand(raw string) bool {
	k := strings.ToLower(strings.TrimSpace(raw))
	_, alias := ormAliases[k]
	return alias || ormShortKeys[OptKey(k)]
}

// IsOption reports whether raw names a tag option, in any accepted spelling.
func IsOption(raw string) bool { return knownOptions[OptionKey(raw)] }

// IsFlagOption reports whether raw names an option that is meaningful without a
// value (pk, autoincrement, notnull, unique, index, …), in any accepted spelling.
func IsFlagOption(raw string) bool { return flagOptions[OptionKey(raw)] }

// GormIgnore is what a gorm ignore entry (OptIgnore) does to its field.
type GormIgnore uint8

const (
	// GormIgnoreField skips the field entirely: `-`, `-:-` and `-:all`.
	GormIgnoreField GormIgnore = iota
	// GormIgnoreMigration keeps the field as a column AutoMigrate never
	// creates, alters or reports: `-:migration`.
	GormIgnoreMigration
)

// ParseGormIgnore reads the value of a gorm ignore entry, in any letter case;
// a bare `-` entry has the value `-` (see Option). ok is false for a value
// GORM does not define, the empty value of `-:` included, which leaves the
// field as it is; the result is then GormIgnoreField.
func ParseGormIgnore(v string) (g GormIgnore, ok bool) {
	switch {
	case v == "-", strings.EqualFold(v, "all"):
		return GormIgnoreField, true
	case strings.EqualFold(v, "migration"):
		return GormIgnoreMigration, true
	}
	return GormIgnoreField, false
}

// IndexOptKey is the key of an option inside a gorm index entry's value,
// index:<name>,<option>,…: priority:2, where:<predicate> and so on. Keys are
// matched in any letter case (see IndexOptionKey).
type IndexOptKey string

// The gorm index options. A gorm tag honors priority, unique, class:UNIQUE,
// where, sort, length, composite, and nullsfirst, nullslast and includedeleted, which GORM
// ignores; the others have no LiteORM form. The comma-separated orm tag attaches none of them
// to an index: a key position, a direction, the place of NULLs, a length and includedeleted
// are written uniqueindex:<name>:<priority>:desc:nullslast:length=<n>:includedeleted there.
const (
	IndexOptPriority   IndexOptKey = "priority"
	IndexOptUnique     IndexOptKey = "unique"
	IndexOptClass      IndexOptKey = "class"
	IndexOptWhere      IndexOptKey = "where"
	IndexOptSort       IndexOptKey = "sort"
	IndexOptLength     IndexOptKey = "length"
	IndexOptExpression IndexOptKey = "expression"
	IndexOptComposite  IndexOptKey = "composite"
	IndexOptOption     IndexOptKey = "option"
	IndexOptCollate    IndexOptKey = "collate"

	// IndexOptIncludeDeleted makes a unique index of a soft-delete model cover the
	// soft-deleted rows too.
	IndexOptIncludeDeleted IndexOptKey = "includedeleted"

	// IndexOptNullsFirst and IndexOptNullsLast place the NULLs of a key column in an index
	// of Postgres.
	IndexOptNullsFirst IndexOptKey = "nullsfirst"
	IndexOptNullsLast  IndexOptKey = "nullslast"
)

// The class and sort values LiteORM honors, in any letter case: an index of
// class UNIQUE is a unique index, and a key column is ascending unless its sort is
// desc.
const (
	IndexClassUnique = "unique"
	IndexSortAsc     = "asc"
	IndexSortDesc    = "desc"
)

// ParseIndexSort reads the sort value of an index key column. ok is false for one
// that is neither asc nor desc.
func ParseIndexSort(v string) (desc, ok bool) {
	v = strings.TrimSpace(v)
	desc = strings.EqualFold(v, IndexSortDesc)
	return desc, desc || strings.EqualFold(v, IndexSortAsc)
}

// ParseIndexLength reads the length value of an index key column: how many of its
// first characters (bytes, in a binary column) the index holds, 0 for the whole
// column. ok is false for one that is not a whole number.
func ParseIndexLength(v string) (n int, ok bool) {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	return n, err == nil && n >= 0
}

// indexOptKeys is every IndexOptKey, in declaration order.
var indexOptKeys = []IndexOptKey{
	IndexOptPriority, IndexOptUnique, IndexOptClass, IndexOptWhere, IndexOptSort,
	IndexOptLength, IndexOptExpression, IndexOptComposite, IndexOptOption, IndexOptCollate,
	IndexOptIncludeDeleted, IndexOptNullsFirst, IndexOptNullsLast,
}

// IndexOptKeys returns every gorm index option key, in declaration order.
func IndexOptKeys() []IndexOptKey { return slices.Clone(indexOptKeys) }

// IndexOptionKey normalizes a raw gorm index option key: trimmed and
// lower-cased. An unknown key is returned in that form too.
func IndexOptionKey(raw string) IndexOptKey {
	return IndexOptKey(strings.ToLower(strings.TrimSpace(raw)))
}

// IsIndexOption reports whether raw, in any letter case, names a gorm index
// option.
func IsIndexOption(raw string) bool { return slices.Contains(indexOptKeys, IndexOptionKey(raw)) }

// AutoTimeUnit is the unit an integer autocreatetime or autoupdatetime field
// stores the Unix time in. A time field stores the time itself and takes no
// unit.
type AutoTimeUnit uint8

const (
	// AutoTimeSeconds is the unit of a bare autocreatetime or autoupdatetime.
	AutoTimeSeconds AutoTimeUnit = iota
	// AutoTimeMillis is the unit the value milli selects.
	AutoTimeMillis
	// AutoTimeNanos is the unit the value nano selects.
	AutoTimeNanos
)

// The autocreatetime and autoupdatetime values that select a unit, matched in
// any letter case.
const (
	AutoTimeMilli = "milli"
	AutoTimeNano  = "nano"
)

// autoTimeUnitNames are the units' names, indexed by unit.
var autoTimeUnitNames = []string{"seconds", "milliseconds", "nanoseconds"}

// String returns the unit's name: "seconds", "milliseconds" or "nanoseconds";
// a value outside the set renders as "AutoTimeUnit(n)".
func (u AutoTimeUnit) String() string {
	if int(u) < len(autoTimeUnitNames) {
		return autoTimeUnitNames[u]
	}
	return "AutoTimeUnit(" + strconv.Itoa(int(u)) + ")"
}

// Unix returns t as a Unix time in the unit.
func (u AutoTimeUnit) Unix(t time.Time) int64 {
	switch u {
	case AutoTimeMillis:
		return t.UnixMilli()
	case AutoTimeNanos:
		return t.UnixNano()
	}
	return t.Unix()
}

// ParseAutoTime reads an autocreatetime or autoupdatetime option of a tag of
// the given kind; unit reports whether its value named a unit. In a db or orm
// tag, a flag value (see ParseFlag) turns it on in seconds or off, milli or nano
// turn it on in that unit, and any other value is an error. A gorm tag reads it
// as GORM does, never with an error: the option is on unless TagKind.Flag reads
// it as off, and then milli or nano select that unit and any other value
// seconds.
func ParseAutoTime(kind TagKind, o Option) (on bool, u AutoTimeUnit, unit bool, err error) {
	if kind == TagGorm && !kind.Flag(o) {
		return false, AutoTimeSeconds, false, nil
	}
	switch {
	case strings.EqualFold(o.Value, AutoTimeMilli):
		return true, AutoTimeMillis, true, nil
	case strings.EqualFold(o.Value, AutoTimeNano):
		return true, AutoTimeNanos, true, nil
	case kind == TagGorm:
		return true, AutoTimeSeconds, false, nil
	}
	on, err = ParseFlag(o.Value, o.HasValue)
	if err != nil {
		return false, AutoTimeSeconds, false, errors.New("want on, off, " + AutoTimeMilli + " or " + AutoTimeNano)
	}
	return on, AutoTimeSeconds, false, nil
}
