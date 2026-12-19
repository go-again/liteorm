package scan

import "strings"

// The tag option keys the orm and query front-ends understand, in canonical
// spelling: column options, then relation options. OptionKey maps every
// accepted spelling (orm and gorm forms, any case) onto one of these, so each
// parser switches on a single registry instead of its own list of aliases.
const (
	OptColumn         = "column"
	OptPK             = "pk"
	OptAutoIncrement  = "autoincrement"
	OptNoAuto         = "noauto"
	OptNotNull        = "notnull"
	OptUnique         = "unique"
	OptUniqueIndex    = "uniqueindex"
	OptIndex          = "index"
	OptSoftDelete     = "soft_delete"
	OptDefault        = "default"
	OptType           = "type"
	OptSize           = "size"
	OptCheck          = "check"
	OptCodec          = "codec"
	OptAutoCreateTime = "autocreatetime"
	OptAutoUpdateTime = "autoupdatetime"
	OptReadOnly       = "readonly"
	OptWriteOnly      = "writeonly"
	OptEmbedded       = "embedded"
	OptEmbeddedPrefix = "embeddedprefix"
	OptNoMigrate      = "nomigrate" // a column AutoMigrate never creates, alters or reports
	OptReadPerm       = "->"        // gorm read permission (->:false = write-only)
	OptWritePerm      = "<-"        // gorm write permission (<-:false = read-only)

	OptFK               = "fk"
	OptReferences       = "references"
	OptM2M              = "m2m"
	OptJoinFK           = "joinfk"
	OptJoinRef          = "joinref"
	OptPolymorphic      = "polymorphic"
	OptPolymorphicID    = "polymorphicid"
	OptPolymorphicType  = "polymorphictype"
	OptPolymorphicValue = "polymorphicvalue"
	OptConstraint       = "constraint"
)

// optionAliases maps alternate spellings onto canonical option keys.
var optionAliases = map[string]string{
	"primarykey":  OptPK,
	"primary_key": OptPK,
	"auto":        OptAutoIncrement,
	"not null":    OptNotNull,
	"softdelete":  OptSoftDelete,
	"serializer":  OptCodec,
	"embed":       OptEmbedded,
	"prefix":      OptEmbeddedPrefix,

	"foreignkey":     OptFK,
	"ref":            OptReferences,
	"many2many":      OptM2M,
	"joinforeignkey": OptJoinFK,
	"joinreferences": OptJoinRef,
	"poly":           OptPolymorphic,
}

// flagOptions are the canonical keys that are meaningful on their own, with no
// value. A bare one in the column-name position of an orm tag is a mistake (the
// author meant it as an option), so tag resolution rejects it there. Options
// that need a value (type, default, size, check, codec, column, …) are absent: a
// bare "type" is a legitimate column name.
var flagOptions = map[string]bool{
	OptPK: true, OptAutoIncrement: true, OptNoAuto: true, OptNotNull: true,
	OptUnique: true, OptUniqueIndex: true, OptIndex: true, OptSoftDelete: true,
	OptAutoCreateTime: true, OptAutoUpdateTime: true, OptReadOnly: true,
	OptWriteOnly: true, OptEmbedded: true, OptNoMigrate: true,
}

// knownOptions is every canonical key the orm tag accepts.
var knownOptions = map[string]bool{
	OptColumn: true, OptPK: true, OptAutoIncrement: true, OptNoAuto: true,
	OptNotNull: true, OptUnique: true, OptUniqueIndex: true, OptIndex: true,
	OptSoftDelete: true, OptDefault: true, OptType: true, OptSize: true,
	OptCheck: true, OptCodec: true, OptAutoCreateTime: true, OptAutoUpdateTime: true,
	OptReadOnly: true, OptWriteOnly: true, OptEmbedded: true, OptEmbeddedPrefix: true,
	OptNoMigrate: true, OptReadPerm: true, OptWritePerm: true,

	OptFK: true, OptReferences: true, OptM2M: true, OptJoinFK: true, OptJoinRef: true,
	OptPolymorphic: true, OptPolymorphicID: true, OptPolymorphicType: true,
	OptPolymorphicValue: true, OptConstraint: true,
}

// OptionKey normalizes a raw option key (trimmed, lower-cased, alias-resolved)
// to its canonical spelling. An unknown key is returned trimmed and lower-cased.
func OptionKey(raw string) string {
	k := strings.ToLower(strings.TrimSpace(raw))
	if c, ok := optionAliases[k]; ok {
		return c
	}
	return k
}

// IsOption reports whether raw names a tag option, in any accepted spelling.
func IsOption(raw string) bool { return knownOptions[OptionKey(raw)] }

// IsFlagOption reports whether raw names an option that is meaningful without a
// value (pk, autoincrement, notnull, unique, index, …), in any accepted spelling.
func IsFlagOption(raw string) bool { return flagOptions[OptionKey(raw)] }
