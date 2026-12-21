package scan

import (
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// pluralTables, when set, makes TableNameOf pluralize the default (no-TableName)
// table name. Off by default; toggled via orm.UsePluralTableNames.
var pluralTables atomic.Bool

// irregularPlurals overrides the rule-based pluralizer for words English doesn't
// inflect regularly. Seeded with common ones; extended via RegisterPlural.
var irregularPlurals sync.Map // snake-case singular word -> plural

// SetPluralTableNames toggles the pluralized default-table-name convention. This
// is the internal switch; the user-facing entry point is orm.UsePluralTableNames.
func SetPluralTableNames(on bool) {
	pluralTables.Store(on)
	generation.Add(1)
}

// RegisterPlural registers an irregular plural for a single snake-case word, e.g.
// RegisterPlural("person", "people") — for names the rule-based pluralizer gets
// wrong. It advances Generation, so a table name derived before the
// registration is derived again. The user-facing entry point is
// orm.RegisterPlural.
func RegisterPlural(singular, plural string) {
	irregularPlurals.Store(singular, plural)
	registeredMu.Lock()
	defer registeredMu.Unlock()
	defer generation.Add(1)
	for i, p := range registeredPlurals {
		if p.singular == singular {
			registeredPlurals[i].plural = plural
			return
		}
	}
	registeredPlurals = append(registeredPlurals, pluralPair{singular, plural})
}

type pluralPair struct{ singular, plural string }

// registeredPlurals are the RegisterPlural entries in registration order. Under
// GormNaming they extend GORM's built-in irregulars (see gormPlural).
var (
	registeredMu      sync.Mutex
	registeredPlurals []pluralPair
)

// uncountable words pluralize to themselves.
var uncountable = map[string]bool{
	"equipment": true, "information": true, "rice": true, "money": true, "news": true,
	"species": true, "series": true, "fish": true, "sheep": true, "deer": true,
}

func init() {
	for s, p := range map[string]string{
		"person": "people", "child": "children", "man": "men", "woman": "women",
		"tooth": "teeth", "foot": "feet", "mouse": "mice", "goose": "geese",
	} {
		irregularPlurals.Store(s, p)
	}
}

// pluralizeTable pluralizes a snake_case table name by inflecting its last
// underscore segment: user -> users, category -> categories, user_profile ->
// user_profiles. It covers standard English rules plus a small set of irregulars;
// register exceptions with RegisterPlural.
func pluralizeTable(snake string) string {
	head, word := "", snake
	if i := strings.LastIndexByte(snake, '_'); i >= 0 {
		head, word = snake[:i+1], snake[i+1:]
	}
	return head + pluralizeWord(word)
}

func pluralizeWord(w string) string {
	if w == "" {
		return w
	}
	if p, ok := irregularPlurals.Load(w); ok {
		return p.(string)
	}
	if uncountable[w] {
		return w
	}
	switch {
	case hasAnySuffix(w, "s", "x", "z", "ch", "sh"):
		return w + "es" // bus->buses, box->boxes, dish->dishes
	case strings.HasSuffix(w, "y") && len(w) >= 2 && !isVowel(w[len(w)-2]):
		return w[:len(w)-1] + "ies" // category->categories (but day->days)
	default:
		return w + "s"
	}
}

func hasAnySuffix(s string, suffixes ...string) bool {
	for _, x := range suffixes {
		if strings.HasSuffix(s, x) {
			return true
		}
	}
	return false
}

func isVowel(b byte) bool {
	switch b {
	case 'a', 'e', 'i', 'o', 'u':
		return true
	}
	return false
}

// gormUncountable are the words GORM's default pluralizer leaves unchanged. Only a
// whole table name matches: "equipment" stays, "user_equipment" does not.
var gormUncountable = map[string]bool{
	"equipment": true, "information": true, "rice": true, "money": true, "species": true,
	"series": true, "fish": true, "sheep": true, "jeans": true, "police": true,
}

// gormIrregular are GORM's built-in irregular plurals, tried in order. Each
// matches as a suffix of the whole name, so "salesperson" -> "salespeople" and
// "human" -> "humen".
var gormIrregular = []pluralPair{
	{"person", "people"}, {"man", "men"}, {"child", "children"},
	{"sex", "sexes"}, {"move", "moves"}, {"mombie", "mombies"},
}

// gormIrregularPlural returns the plural of the first irregular that s ends in:
// GORM's built-ins, then the RegisterPlural entries.
func gormIrregularPlural(s string) (string, bool) {
	registeredMu.Lock()
	defer registeredMu.Unlock()
	for _, pairs := range [][]pluralPair{gormIrregular, registeredPlurals} {
		for _, p := range pairs {
			if base, ok := strings.CutSuffix(s, p.singular); ok {
				return base + p.plural, true
			}
		}
	}
	return "", false
}

// pluralRule replaces the last cut bytes of a name it matches with add.
type pluralRule struct {
	match func(string) bool
	cut   int
	add   string
}

// gormPluralRules are GORM's suffix rules; the first match decides, so the
// order is part of the rules.
var gormPluralRules = []pluralRule{
	{suffix("quiz"), 0, "zes"},
	{whole("oxen"), 0, ""},
	{whole("ox"), 0, "en"},
	{whole("mice", "lice"), 0, ""},
	{whole("mouse", "louse"), 4, "ice"},
	{suffix("matrix", "matrex", "vertix", "vertex", "indix", "index"), 2, "ices"},
	{suffix("x", "ch", "ss", "sh"), 0, "es"},
	{suffix("quy"), 1, "ies"},
	{suffixAfter("y", func(b byte) bool { return !isVowel(b) && b != 'y' }), 1, "ies"},
	{suffix("hive"), 0, "s"},
	{suffixAfter("fe", func(b byte) bool { return b != 'f' }), 2, "ves"},
	{suffix("lf", "rf"), 1, "ves"},
	{suffix("sis"), 2, "es"},
	{suffix("ta", "ia"), 0, ""},
	{suffix("tum", "ium"), 2, "a"},
	{suffix("buffalo", "tomato"), 0, "es"},
	{suffix("bus"), 0, "es"},
	{suffix("alias", "status"), 0, "es"},
	{suffix("octopi", "viri"), 0, ""},
	{suffix("octopus", "virus"), 2, "i"},
	{whole("axis", "testis"), 2, "es"},
	{suffix("s"), 0, ""},
	{suffixAfter("", func(b byte) bool { return b >= 'a' && b <= 'z' }), 0, "s"},
}

// whole matches exactly one of names.
func whole(names ...string) func(string) bool {
	return func(s string) bool { return slices.Contains(names, s) }
}

// suffix matches a name ending in one of suffixes.
func suffix(suffixes ...string) func(string) bool {
	return func(s string) bool { return hasAnySuffix(s, suffixes...) }
}

// suffixAfter matches a name ending in end whose byte before end exists and
// satisfies ok.
func suffixAfter(end string, ok func(byte) bool) func(string) bool {
	return func(s string) bool {
		base, found := strings.CutSuffix(s, end)
		return found && base != "" && ok(base[len(base)-1])
	}
}

// gormPlural pluralizes a lower-case snake_case name the way GORM's default
// naming strategy does: the whole name is inflected (not just its last segment)
// by the first matching rule among uncountables, irregulars (built-in, then
// RegisterPlural entries) and suffix rules.
func gormPlural(s string) string {
	if gormUncountable[s] {
		return s
	}
	if p, ok := gormIrregularPlural(s); ok {
		return p
	}
	for _, r := range gormPluralRules {
		if r.match(s) {
			return s[:len(s)-r.cut] + r.add
		}
	}
	return s
}
