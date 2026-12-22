package migrate

import (
	"testing"
	"unicode/utf8"
)

func TestDollarTag(t *testing.T) {
	for _, c := range []struct {
		s    string
		i    int
		want string
	}{
		{"$$ body $$", 0, "$$"},
		{"AS $fn$ body $fn$", 3, "$fn$"},
		{"$_a1$", 0, "$_a1$"},
		{"$1", 0, ""},        // a positional parameter
		{"$1$", 0, ""},       // a tag does not start with a digit
		{"t$x$1", 1, ""},     // continues an identifier
		{"$$$", 1, ""},       // follows a '$'
		{"$abc", 0, ""},      // never closed
		{"ü$t$", 2, "$t$"},   // byte index after a multi-byte rune
		{"$t-x$", 0, ""},     // '-' is not a tag character
		{"(ü)$q$", 4, "$q$"}, //
	} {
		if n := dollarTag([]byte(c.s), c.i); c.s[c.i:c.i+n] != c.want {
			t.Errorf("dollarTag(%q, %d) = %q, want %q", c.s, c.i, c.s[c.i:c.i+n], c.want)
		}
	}
}

// FuzzDollarTag checks that dollarTag reads the same tag from the byte view of
// a text (the line scanner's) as from its rune view (the splitter's), at every
// '$'.
func FuzzDollarTag(f *testing.F) {
	for _, seed := range []string{"$$", "$a$ x $a$", "t$x$1", "ü$ü$", "é$t$", "$1$", "\xff$a$"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, s string) {
		b, r := []byte(s), []rune(s)
		ri := 0
		for bi := 0; bi < len(b); ri++ {
			_, size := utf8.DecodeRune(b[bi:])
			if b[bi] == '$' {
				nb, nr := dollarTag(b, bi), dollarTag(r, ri)
				if nb != nr || s[bi:bi+nb] != string(r[ri:ri+nr]) {
					t.Fatalf("dollarTag at %q[%d]: bytes %q, runes %q", s, bi, s[bi:bi+nb], string(r[ri:ri+nr]))
				}
			}
			bi += size
		}
	})
}
