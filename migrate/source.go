package migrate

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	splitRe  = regexp.MustCompile(`^(\d+)_(.+)\.(up|down)\.sql$`) // golang-migrate
	singleRe = regexp.MustCompile(`^(\d+)_(.+)\.sql$`)            // goose-annotated or plain
)

// Load reads migrations from the root of fsys (e.g. an embed.FS subtree). It
// auto-detects three on-disk formats so adopters keep their history:
//   - golang-migrate split: NNN_name.up.sql / NNN_name.down.sql
//   - goose- or sql-migrate-annotated single file: -- +goose Up / -- +goose Down
//     (also -- +migrate Up / -- +migrate Down)
//   - plain numbered single file: NNN_name.sql (up-only)
//
// A step that must not run inside a transaction (Postgres CREATE INDEX
// CONCURRENTLY, SQLite PRAGMA foreign_keys) carries the header line
//
//	-- liteorm:no-transaction
//
// before the first statement of its file; comment lines and /* … */ block
// comments may precede it. In a split file it marks that direction only; in a
// single file it marks both directions when it precedes the first section
// marker, or one direction when it sits at the top of that section. The
// established opt-outs of the other formats are honoured too: goose's
// -- +goose NO TRANSACTION marks both directions of its file, and sql-migrate's
// -- +migrate Up notransaction / -- +migrate Down notransaction mark one
// direction. Annotations are read more leniently than goose reads them:
// "--+goose" and "-- +goose" alike, any whitespace between words, any case. The
// result lands in [Migration.UpNoTx] / [Migration.DownNoTx].
//
// Directives are strict, so a typo can't silently drop the opt-out: any
// "-- liteorm:" comment line other than the known directive is an error (text
// may follow the directive only after whitespace and "--", as a comment), and
// so is a directive placed after a statement. That includes the code
// generator's -- liteorm:arg and -- liteorm:result directives, which have no
// meaning in a migration. Only a "-- liteorm:" line that seems to sit inside a
// string or a dollar-quoted body may be data: there an unknown directive is not
// an error, though the known directive still counts. Section markers are read
// line by line, as goose reads them, whatever quote seems open. SQL before the
// first section marker of an annotated file would never run, so, as in goose,
// it is an error, and so is a goose StatementBegin marker without its
// StatementEnd.
//
// Each version is defined once: two files for one direction of a version (two
// up files, or two single files such as 001_a.sql and 1_b.sql, which parse to
// the same version), a single file and a split file at one version, or an
// up/down pair whose names differ are an error naming both files.
//
// A down body with no statements, empty or only comments and blank lines (the
// comment [WritePair] writes for an empty down, or a goose Down section holding
// only comments), is loaded as an empty [Migration.Down]: the step is
// irreversible, and [Migrator.Down] refuses it. An up body with no statements
// is allowed; applying it only records its version.
//
// Returned migrations are sorted by version.
func Load(fsys fs.FS) ([]Migration, error) {
	ents, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	byV := map[uint64]*Migration{}
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		content, err := fs.ReadFile(fsys, e.Name())
		if err != nil {
			return nil, err
		}
		ver, name, dir, ok := parseName(e.Name())
		if !ok {
			return nil, fmt.Errorf("migrate: unrecognized migration filename %q (want NNN_name.sql or NNN_name.up/down.sql)", e.Name())
		}
		mig := byV[ver]
		if mig == nil {
			mig = &Migration{Version: ver, Name: name}
			byV[ver] = mig
		}
		if err := checkDuplicate(mig, e.Name(), name, dir); err != nil {
			return nil, err
		}
		switch dir {
		case "up", "down":
			noTx, err := splitFileNoTx(string(content))
			if err != nil {
				return nil, fmt.Errorf("migrate: %s: %w", e.Name(), err)
			}
			if dir == "up" {
				mig.Up, mig.UpNoTx, mig.upFile = string(content), noTx, e.Name()
			} else {
				mig.Down, mig.DownNoTx, mig.downFile = string(content), noTx, e.Name()
			}
		default: // single file
			sec, err := splitAnnotated(string(content))
			if err != nil {
				return nil, fmt.Errorf("migrate: %s: %w", e.Name(), err)
			}
			mig.Up, mig.Down = sec.up, sec.down
			mig.UpNoTx, mig.DownNoTx = sec.upNoTx, sec.downNoTx
			mig.upFile, mig.downFile = e.Name(), e.Name()
		}
	}
	out := make([]Migration, 0, len(byV))
	for _, m := range byV {
		if _, err := parseStatements(m.Up); err != nil {
			return nil, fmt.Errorf("migrate: %s: %w", m.upFile, err)
		}
		down, err := parseStatements(m.Down)
		if err != nil {
			return nil, fmt.Errorf("migrate: %s: %w", m.downFile, err)
		}
		if len(down) == 0 {
			// A down body with no statements (empty, or only comments, as
			// WritePair writes for an irreversible step) has nothing to undo:
			// the step is irreversible.
			m.Down, m.DownNoTx = "", false
		}
		out = append(out, *m)
	}
	sortMigs(out)
	return out, nil
}

// checkDuplicate reports a migration file whose version another file already
// claims for the same direction, or that cannot pair with it: two files for one
// direction (two up files, or two single files such as 001_a.sql and 1_b.sql),
// a single file and a split file, or an up/down pair whose names differ. mig is
// the version's entry so far; file, name and dir describe the file being added
// (dir is "" for a single file).
func checkDuplicate(mig *Migration, file, name, dir string) error {
	dup := func(other, why string) error {
		return fmt.Errorf("migrate: %s and %s both define version %d (%s)", other, file, mig.Version, why)
	}
	if dir == "" {
		if other := cmp.Or(mig.upFile, mig.downFile); other != "" {
			return dup(other, "a single-file migration holds both directions of its version")
		}
		return nil
	}
	same, other := mig.upFile, mig.downFile
	if dir == "down" {
		same, other = other, same
	}
	switch {
	case same != "":
		return dup(same, "a direction may have only one file")
	case other == "":
		return nil
	case !strings.HasSuffix(other, ".up.sql") && !strings.HasSuffix(other, ".down.sql"):
		return dup(other, "a single-file migration cannot be paired with a split file")
	case mig.Name != name:
		return dup(other, "the up and down files of a pair must have the same name")
	}
	return nil
}

func parseName(file string) (version uint64, name, dir string, ok bool) {
	if mt := splitRe.FindStringSubmatch(file); mt != nil {
		v, err := strconv.ParseUint(mt[1], 10, 64)
		if err != nil {
			return 0, "", "", false
		}
		return v, mt[2], mt[3], true
	}
	if mt := singleRe.FindStringSubmatch(file); mt != nil {
		v, err := strconv.ParseUint(mt[1], 10, 64)
		if err != nil {
			return 0, "", "", false
		}
		return v, mt[2], "", true
	}
	return 0, "", "", false
}

// noTxDirective is the liteorm directive that opts a step out of its transaction.
const noTxDirective = "liteorm:no-transaction"

// errLateNoTx reports a no-transaction directive that follows a statement, where
// it can no longer be a header line.
var errLateNoTx = errors.New("-- " + noTxDirective + " must precede the first statement")

// errPreambleSQL reports SQL before the first section marker of an annotated
// file, which would never run.
var errPreambleSQL = errors.New("SQL before the first -- +goose Up / -- +migrate Up marker would never run; move it into a section or remove it")

// parseDirective inspects the body of a line comment (the text after "--") for
// a liteorm directive. It reports whether the line is the no-transaction
// directive, and errors on any other "liteorm:" line: an unknown or misspelt
// directive, or trailing text not introduced by whitespace and "--". Matching
// is case-insensitive, like the goose and sql-migrate annotations.
func parseDirective(body string) (bool, error) {
	body = strings.TrimSpace(body)
	if !strings.HasPrefix(strings.ToLower(body), "liteorm:") {
		return false, nil
	}
	name, rest := body, ""
	if i := strings.IndexFunc(body, unicode.IsSpace); i >= 0 {
		name, rest = body[:i], strings.TrimSpace(body[i:])
	}
	if !strings.EqualFold(name, noTxDirective) || (rest != "" && !strings.HasPrefix(rest, "--")) {
		return false, fmt.Errorf("unknown directive %q (the known directive is -- %s)", "-- "+body, noTxDirective)
	}
	return true, nil
}

// lineScanner classifies the lines of a migration file in order, carrying
// block-comment, quoted-text and dollar-quote state from one line to the next.
//
// That state is a best guess: the scanner knows neither backslash escapes
// (MySQL 'it\'s', Postgres E'it\'s') nor MySQL # comments, so it can believe a
// quote is open when it is not. It therefore never decides on its own whether a
// line is a marker: goose and sql-migrate read files line by line, and a line
// that starts with "--" is a comment line to them whatever came before it.
type lineScanner struct {
	inBlock bool   // inside /* … */
	quote   byte   // inside '…', "…" or `…` (the quote byte), or 0
	dollar  string // inside a $tag$ … $tag$ body (the tag), or ""
}

// scannedLine is one classified line.
type scannedLine struct {
	// comment reports a line comment: one whose first non-blank text is "--",
	// or whose first content outside comments, strings and dollar-quoted bodies
	// is "--" (after a block comment, say). body is the text after "--". A line
	// comment is always checked for a section marker.
	comment bool
	body    string
	// inBlock reports a comment line inside a /* … */ comment: a directive on it
	// is commented out.
	inBlock bool
	// inQuote reports a comment line that starts while the scanner believes a
	// string or dollar-quoted body is open, so it may be data: a valid directive
	// on it still counts, but an unknown "-- liteorm:" line is not an error.
	inQuote bool
	// sql reports that the line carries something outside comments.
	sql bool
}

// directive reports whether the line is the no-transaction directive, and
// errors on an unknown "-- liteorm:" directive (see parseDirective).
func (l scannedLine) directive() (bool, error) {
	if !l.comment || l.inBlock {
		return false, nil
	}
	ok, err := parseDirective(l.body)
	if err != nil && l.inQuote {
		return false, nil
	}
	return ok, err
}

// reset forgets any carried state, at a section marker: a quote cannot span
// sections, so whatever the scanner believed was open was a misreading.
func (s *lineScanner) reset() { *s = lineScanner{} }

// scan classifies one line and advances the carried state over it.
func (s *lineScanner) scan(line string) scannedLine {
	inBlock, inQuote := s.inBlock, s.quote != 0 || s.dollar != ""
	sql, body, comment := s.advance(line)
	if t := strings.TrimLeft(line, " \t"); strings.HasPrefix(t, "--") && (inBlock || inQuote) {
		return scannedLine{comment: true, body: t[2:], inBlock: inBlock, inQuote: inQuote}
	}
	if comment {
		return scannedLine{comment: true, body: body}
	}
	return scannedLine{sql: sql}
}

// advance walks line, updating the carried state. It reports whether the line
// carries anything outside comments (strings and dollar-quoted bodies count),
// and, when its first such content is "--", the comment body.
func (s *lineScanner) advance(line string) (sql bool, body string, comment bool) {
	for i := 0; i < len(line); {
		switch {
		case s.inBlock:
			j := strings.Index(line[i:], "*/")
			if j < 0 {
				return sql, "", false
			}
			i, s.inBlock = i+j+2, false
			continue
		case s.quote != 0:
			j := strings.IndexByte(line[i:], s.quote)
			if j < 0 {
				return true, "", false
			}
			i, s.quote = i+j+1, 0
			continue
		case s.dollar != "":
			j := strings.Index(line[i:], s.dollar)
			if j < 0 {
				return true, "", false
			}
			i, s.dollar = i+j+len(s.dollar), ""
			continue
		}
		switch c := line[i]; {
		case c == ' ' || c == '\t' || c == '\r':
			i++
		case strings.HasPrefix(line[i:], "--"):
			if !sql {
				return false, line[i+2:], true
			}
			return sql, "", false
		case strings.HasPrefix(line[i:], "/*"):
			i, s.inBlock = i+2, true
		case c == '\'' || c == '"' || c == '`':
			sql, s.quote = true, c
			i++
		case c == '$':
			sql = true
			if tag, ok := dollarTag([]rune(line), utf8.RuneCountInString(line[:i])); ok {
				s.dollar = tag
				i += len(tag)
			} else {
				i++
			}
		default:
			sql = true
			i++
		}
	}
	return sql, "", false
}

// splitFileNoTx reports whether a split-format file opts out of the per-step
// transaction via the liteorm directive before its first statement.
func splitFileNoTx(content string) (bool, error) {
	var sc lineScanner
	noTx, sawSQL := false, false
	for ln := range strings.SplitSeq(content, "\n") {
		l := sc.scan(ln)
		if !l.comment {
			sawSQL = sawSQL || l.sql
			continue
		}
		directive, err := l.directive()
		if err != nil {
			return false, err
		}
		if directive {
			if sawSQL {
				return false, errLateNoTx
			}
			noTx = true
		}
	}
	return noTx, nil
}

// annotation is a goose or sql-migrate marker line.
type annotation int

const (
	annNone           annotation = iota
	annUp                        // -- +goose Up / -- +migrate Up
	annDown                      // -- +goose Down / -- +migrate Down
	annNoTxFile                  // -- +goose NO TRANSACTION
	annStatementBegin            // -- +goose StatementBegin, -- +migrate StatementBegin
	annStatementEnd              // -- +goose StatementEnd, -- +migrate StatementEnd
)

// parseAnnotation reads a goose or sql-migrate marker from a line-comment body,
// normalised the way those tools read them: "--+goose" and "-- +goose" alike,
// any run of whitespace between words, any case. noTx reports sql-migrate's
// per-direction "notransaction" option.
func parseAnnotation(body string) (a annotation, noTx bool) {
	f := strings.Fields(strings.ToLower(body))
	if len(f) < 2 || (f[0] != "+goose" && f[0] != "+migrate") {
		return annNone, false
	}
	switch {
	case f[1] == "up":
		return annUp, f[0] == "+migrate" && slices.Contains(f[2:], "notransaction")
	case f[1] == "down":
		return annDown, f[0] == "+migrate" && slices.Contains(f[2:], "notransaction")
	case f[0] == "+goose" && f[1] == "no" && len(f) > 2 && f[2] == "transaction":
		return annNoTxFile, false
	case f[1] == "statementbegin":
		return annStatementBegin, false
	case f[1] == "statementend":
		return annStatementEnd, false
	}
	return annNone, false
}

// annotated is a single-file migration split into its directions.
type annotated struct {
	up, down         string
	upNoTx, downNoTx bool
}

// splitAnnotated extracts up/down sections from a goose- or sql-migrate-annotated
// file along with each direction's no-transaction flag. A file with no section
// markers is treated as up-only. A liteorm directive before the first marker
// covers both directions; one at the top of a section covers that direction.
// SQL before the first marker is an error (errPreambleSQL).
func splitAnnotated(content string) (annotated, error) {
	var out annotated
	var sc lineScanner
	var ups, downs []string
	section := ""
	seen, fileNoTx, preambleLate := false, false, false
	sawSQL := map[string]bool{}
	for ln := range strings.SplitSeq(content, "\n") {
		l := sc.scan(ln)
		if l.comment {
			ann, noTx := parseAnnotation(l.body)
			if ann != annNone {
				sc.reset()
			}
			switch ann {
			case annUp:
				section, seen = "up", true
				out.upNoTx = out.upNoTx || noTx
				continue
			case annDown:
				section, seen = "down", true
				out.downNoTx = out.downNoTx || noTx
				continue
			case annNoTxFile:
				fileNoTx = true // goose applies it to the whole file
				continue
			case annStatementBegin, annStatementEnd:
				// Kept in the section: the statement splitter treats the lines
				// between them as one statement.
			}
			directive, err := l.directive()
			if err != nil {
				return annotated{}, err
			}
			if directive {
				switch {
				case section == "":
					preambleLate = preambleLate || sawSQL[""]
					fileNoTx = true
				case sawSQL[section]:
					return annotated{}, errLateNoTx
				case section == "up":
					out.upNoTx = true
				default:
					out.downNoTx = true
				}
			}
		} else if l.sql {
			sawSQL[section] = true
		}
		switch section {
		case "up":
			ups = append(ups, ln)
		case "down":
			downs = append(downs, ln)
		}
	}
	if seen && sawSQL[""] {
		// goose and sql-migrate don't run SQL placed before the first marker;
		// rather than drop it silently, report it.
		return annotated{}, errPreambleSQL
	}
	if !seen { // plain file: up-only, and every line is a real statement
		if preambleLate {
			return annotated{}, errLateNoTx
		}
		return annotated{up: content, upNoTx: fileNoTx}, nil
	}
	if fileNoTx {
		out.upNoTx, out.downNoTx = true, true
	}
	out.up, out.down = strings.Join(ups, "\n"), strings.Join(downs, "\n")
	return out, nil
}
