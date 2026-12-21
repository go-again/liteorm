package scan

import "testing"

// TestGormPlural covers every rule of GORM's default pluralizer, and the pairs
// of rules whose order decides the result.
func TestGormPlural(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},

		// Uncountable: the whole name only.
		{"equipment", "equipment"}, {"information", "information"}, {"rice", "rice"},
		{"money", "money"}, {"species", "species"}, {"series", "series"},
		{"fish", "fish"}, {"sheep", "sheep"}, {"jeans", "jeans"}, {"police", "police"},
		{"user_equipment", "user_equipments"}, {"user_fish", "user_fishes"},
		{"user_money", "user_moneys"},

		// Irregular: any suffix.
		{"person", "people"}, {"salesperson", "salespeople"}, {"man", "men"},
		{"woman", "women"}, {"human", "humen"}, {"child", "children"},
		{"grand_child", "grand_children"}, {"sex", "sexes"}, {"move", "moves"},
		{"mombie", "mombies"},

		// Suffix rules, in order.
		{"quiz", "quizzes"}, {"pop_quiz", "pop_quizzes"},
		{"oxen", "oxen"}, {"ox", "oxen"}, {"box", "boxes"}, {"musk_ox", "musk_oxes"}, {"musk_oxen", "musk_oxens"},
		{"mice", "mice"}, {"lice", "lice"}, {"dormice", "dormices"},
		{"mouse", "mice"}, {"louse", "lice"}, {"dormouse", "dormouses"}, {"house", "houses"},
		{"matrix", "matrices"}, {"matrex", "matrices"}, {"vertix", "vertices"},
		{"vertex", "vertices"}, {"indix", "indices"}, {"index", "indices"}, {"db_index", "db_indices"},
		{"tax", "taxes"}, {"branch", "branches"}, {"address", "addresses"}, {"dish", "dishes"},
		{"category", "categories"}, {"soliloquy", "soliloquies"}, {"day", "days"},
		{"guy", "guys"}, {"y", "ys"}, {"xyy", "xyys"}, {"a_y", "a_ies"}, {"a1y", "a1ies"},
		{"hive", "hives"}, {"archive", "archives"},
		{"knife", "knives"}, {"safe", "saves"}, {"giraffe", "giraffes"}, {"fe", "fes"}, {"_fe", "_ves"},
		{"shelf", "shelves"}, {"scarf", "scarves"}, {"leaf", "leafs"}, {"staff", "staffs"}, {"lf", "lves"}, {"f", "fs"},
		{"analysis", "analyses"}, {"sis", "ses"},
		{"data", "data"}, {"media", "media"}, {"schema", "schemas"}, {"a", "as"},
		{"datum", "data"}, {"medium", "media"}, {"forum", "forums"}, {"um", "ums"},
		{"buffalo", "buffaloes"}, {"tomato", "tomatoes"}, {"photo", "photos"},
		{"bus", "buses"}, {"syllabus", "syllabuses"},
		{"alias", "aliases"}, {"status", "statuses"}, {"order_status", "order_statuses"},
		{"octopi", "octopi"}, {"viri", "viri"}, {"octopus", "octopi"}, {"virus", "viri"},
		{"axis", "axes"}, {"testis", "testes"}, {"x_axis", "x_axis"},
		{"news", "news"}, {"users", "users"}, {"campus", "campus"},
		{"user", "users"}, {"chat_msg", "chat_msgs"},

		// A name that does not end in a lower-case letter stays.
		{"log_2024", "log_2024"}, {"user_", "user_"}, {"café", "café"},
	}
	for _, c := range cases {
		if got := gormPlural(c.in); got != c.want {
			t.Errorf("gormPlural(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
