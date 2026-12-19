package scan

import (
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

// gormPlural pluralizes a lower-case snake_case name the way GORM's default
// naming strategy does: the whole name is inflected (not just its last segment)
// by the first matching rule among uncountables, irregulars (built-in, then
// RegisterPlural entries) and suffix rules.
func gormPlural(s string) string {
	if gormUncountable[s] {
		return s
	}
	for _, p := range gormIrregular {
		if base, ok := strings.CutSuffix(s, p.singular); ok {
			return base + p.plural
		}
	}
	registeredMu.Lock()
	for _, p := range registeredPlurals {
		if base, ok := strings.CutSuffix(s, p.singular); ok {
			registeredMu.Unlock()
			return base + p.plural
		}
	}
	registeredMu.Unlock()
	n := len(s)
	at := func(i int) byte { // s[i] counted from the end (1 = last byte), 0 when out of range
		if i > n {
			return 0
		}
		return s[n-i]
	}
	switch {
	case strings.HasSuffix(s, "quiz"):
		return s + "zes"
	case s == "oxen":
		return s
	case s == "ox":
		return "oxen"
	case s == "mice" || s == "lice":
		return s
	case s == "mouse" || s == "louse":
		return s[:1] + "ice"
	case hasAnySuffix(s, "matrix", "matrex", "vertix", "vertex", "indix", "index"):
		return s[:n-2] + "ices"
	case hasAnySuffix(s, "x", "ch", "ss", "sh"):
		return s + "es"
	case n >= 2 && at(1) == 'y' && (!isVowel(at(2)) && at(2) != 'y' || strings.HasSuffix(s, "quy")):
		return s[:n-1] + "ies"
	case strings.HasSuffix(s, "hive"):
		return s + "s"
	case n >= 3 && strings.HasSuffix(s, "fe") && at(3) != 'f':
		return s[:n-2] + "ves"
	case n >= 2 && at(1) == 'f' && (at(2) == 'l' || at(2) == 'r'):
		return s[:n-1] + "ves"
	case strings.HasSuffix(s, "sis"):
		return s[:n-2] + "es"
	case n >= 2 && at(1) == 'a' && (at(2) == 't' || at(2) == 'i'):
		return s
	case n >= 3 && strings.HasSuffix(s, "um") && (at(3) == 't' || at(3) == 'i'):
		return s[:n-2] + "a"
	case hasAnySuffix(s, "buffalo", "tomato"):
		return s + "es"
	case strings.HasSuffix(s, "bus"):
		return s + "es"
	case hasAnySuffix(s, "alias", "status"):
		return s + "es"
	case hasAnySuffix(s, "octopi", "viri"):
		return s
	case hasAnySuffix(s, "octopus", "virus"):
		return s[:n-2] + "i"
	case s == "axis" || s == "testis":
		return s[:n-2] + "es"
	case strings.HasSuffix(s, "s"):
		return s
	case n >= 1 && at(1) >= 'a' && at(1) <= 'z':
		return s + "s"
	}
	return s
}
