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
// established opt-outs of the other formats are honored too: goose's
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
// up/down pair whose names differ are an error naming both files. A down file
// with no up file of its version is an error naming it: loading it alone would
// record its version as applied without running anything, and a later Rollback
// would then run its statements.
//
// A down body with no statements, empty or only comments and blank lines (the
// comment [WritePair] writes for an empty down, or a goose Down section holding
// only comments), is loaded as an empty [Migration.Down]: the step is
// irreversible, and [Migrator.Rollback] refuses it. An up body with no statements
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
		f, err := readMigrationFile(fsys, e.Name())
		if err != nil {
			return nil, err
		}
		mig := byV[f.version]
		if mig == nil {
			mig = &Migration{Version: f.version, Name: f.name}
			byV[f.version] = mig
		}
		if err := mig.addFile(f); err != nil {
			return nil, err
		}
	}
	out := make([]Migration, 0, len(byV))
	for _, m := range byV {
		if m.upFile == "" {
			return nil, fmt.Errorf("migrate: %s has no matching up file (%s)", m.downFile, strings.TrimSuffix(m.downFile, ".down.sql")+".up.sql")
		}
		if err := m.validateStatements(); err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	sortMigs(out)
	return out, nil
}

// loadSyntax is how Load reads a body: the syntax under which the most text is
// SQL (see validateStatements).
var loadSyntax = syntax{execComments: true, mariaDBExec: true}

// migrationFile is one migration file as read from disk, with the version, name
// and direction its file name gives (dirNone for a single file).
type migrationFile struct {
	file    string
	content string
	version uint64
	name    string
	dir     direction
}

// readMigrationFile reads the named file and parses its file name.
func readMigrationFile(fsys fs.FS, file string) (migrationFile, error) {
	content, err := fs.ReadFile(fsys, file)
	if err != nil {
		return migrationFile{}, err
	}
	ver, name, dir, ok := parseName(file)
	if !ok {
		return migrationFile{}, fmt.Errorf("migrate: unrecognized migration filename %q (want NNN_name.sql or NNN_name.up/down.sql)", file)
	}
	text := strings.TrimPrefix(string(content), "\ufeff") // the byte order mark some editors write
	return migrationFile{file: file, content: text, version: ver, name: name, dir: dir}, nil
}

// addFile adds f to its version's migration: the direction a split file holds,
// or both directions of a single file, with their no-transaction flags. A file
// that clashes with one already added is an error (see checkDuplicate).
func (m *Migration) addFile(f migrationFile) error {
	if err := checkDuplicate(m, f.file, f.name, f.dir); err != nil {
		return err
	}
	switch f.dir {
	case dirUp, dirDown:
		noTx, err := splitFileNoTx(f.content)
		if err != nil {
			return fmt.Errorf("migrate: %s: %w", f.file, err)
		}
		if f.dir == dirUp {
			m.Up, m.UpNoTx, m.upFile = f.content, noTx, f.file
		} else {
			m.Down, m.DownNoTx, m.downFile = f.content, noTx, f.file
		}
	default: // single file
		sec, err := splitAnnotated(f.content)
		if err != nil {
			return fmt.Errorf("migrate: %s: %w", f.file, err)
		}
		m.Up, m.Down = sec.up, sec.down
		m.UpNoTx, m.DownNoTx = sec.upNoTx, sec.downNoTx
		m.upFile, m.downFile = f.file, f.file
	}
	return nil
}

// validateStatements checks that both bodies split into statements, and makes
// a down body with no statements empty: with nothing to undo (empty, or only
// comments, as WritePair writes for an irreversible step), the step is
// irreversible. Load knows no dialect, so a down body counts as empty only when
// no dialect would run anything in it: an executable comment (/*! … */ or
// /*M! … */) is SQL, and so are a '#' line and a GO line, which Down then reads with the
// session's dialect.
func (m *Migration) validateStatements() error {
	if _, err := parseStatements(m.Up, loadSyntax); err != nil {
		return fmt.Errorf("migrate: %s: %w", m.upFile, err)
	}
	down, err := parseStatements(m.Down, loadSyntax)
	if err != nil {
		return fmt.Errorf("migrate: %s: %w", m.downFile, err)
	}
	if len(down) == 0 {
		m.Down, m.DownNoTx = "", false
	}
	return nil
}

// checkDuplicate reports a migration file whose version another file already
// claims for the same direction, or that cannot pair with it: two files for one
// direction (two up files, or two single files such as 001_a.sql and 1_b.sql),
// a single file and a split file, or an up/down pair whose names differ. mig is
// the version's entry so far; file, name and dir describe the file being added
// (dir is dirNone for a single file).
func checkDuplicate(mig *Migration, file, name string, dir direction) error {
	dup := func(other, why string) error {
		return fmt.Errorf("migrate: %s and %s both define version %d (%s)", other, file, mig.Version, why)
	}
	if dir == dirNone {
		if other := cmp.Or(mig.upFile, mig.downFile); other != "" {
			return dup(other, "a single-file migration holds both directions of its version")
		}
		return nil
	}
	same, other := mig.upFile, mig.downFile
	if dir == dirDown {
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

// parseName reads a migration file name: NNN_name.up.sql and NNN_name.down.sql
// give that direction, NNN_name.sql gives dirNone (a single file).
func parseName(file string) (version uint64, name string, dir direction, ok bool) {
	if mt := splitRe.FindStringSubmatch(file); mt != nil {
		v, err := strconv.ParseUint(mt[1], 10, 64)
		if err != nil {
			return 0, "", dirNone, false
		}
		dir = dirUp
		if mt[3] == dirDown.String() {
			dir = dirDown
		}
		return v, mt[2], dir, true
	}
	if mt := singleRe.FindStringSubmatch(file); mt != nil {
		v, err := strconv.ParseUint(mt[1], 10, 64)
		if err != nil {
			return 0, "", dirNone, false
		}
		return v, mt[2], dirNone, true
	}
	return 0, "", dirNone, false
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
// directive, and errors on any other "liteorm:" line: an unknown or misspelled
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
	var lb []byte // line as bytes, made at the first '$' that may open a tag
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
		case isSpace(c):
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
			if lb == nil {
				lb = []byte(line)
			}
			if n := dollarTag(lb, i); n > 0 {
				s.dollar = line[i : i+n]
				i += n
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
// normalized the way those tools read them: "--+goose" and "-- +goose" alike,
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
	var p annotatedParser
	for ln := range strings.SplitSeq(content, "\n") {
		if err := p.line(ln); err != nil {
			return annotated{}, err
		}
	}
	return p.result(content)
}

// annotatedSection is what splitAnnotated gathers for one direction, or, under
// dirNone, for the preamble before the first section marker.
type annotatedSection struct {
	lines []string // the section's lines (not kept for the preamble)
	sql   bool     // the section holds SQL
	// noTx marks the direction no-transaction. On the preamble it covers the
	// whole file: a liteorm directive there, or goose's NO TRANSACTION anywhere.
	noTx bool
	// lateNoTx (preamble only) records a directive after SQL. It is an error
	// only in a plain file: in an annotated one the preamble SQL itself is.
	lateNoTx bool
}

// annotatedParser is splitAnnotated's state: the section the next line belongs
// to, and what each section has gathered so far.
type annotatedParser struct {
	sc   lineScanner
	cur  direction // dirNone until the first section marker
	secs [3]annotatedSection
}

// line feeds one line to the parser.
func (p *annotatedParser) line(ln string) error {
	l := p.sc.scan(ln)
	sec := &p.secs[p.cur]
	if !l.comment {
		sec.sql = sec.sql || l.sql
		sec.keep(p.cur, ln)
		return nil
	}
	ann, noTx := parseAnnotation(l.body)
	if ann != annNone {
		p.sc.reset()
	}
	switch ann {
	case annUp, annDown:
		p.cur = dirUp
		if ann == annDown {
			p.cur = dirDown
		}
		p.secs[p.cur].noTx = p.secs[p.cur].noTx || noTx
		return nil
	case annNoTxFile:
		p.secs[dirNone].noTx = true // goose applies it to the whole file
		return nil
	case annStatementBegin, annStatementEnd:
		// Kept in the section: the statement splitter treats the lines between
		// them as one statement.
	}
	directive, err := l.directive()
	if err != nil {
		return err
	}
	if directive {
		if sec.sql {
			if p.cur != dirNone {
				return errLateNoTx
			}
			sec.lateNoTx = true
		}
		sec.noTx = true
	}
	sec.keep(p.cur, ln)
	return nil
}

// keep appends ln to the section's lines; the preamble keeps none.
func (s *annotatedSection) keep(dir direction, ln string) {
	if dir != dirNone {
		s.lines = append(s.lines, ln)
	}
}

// result returns the split file once every line of content has been fed.
func (p *annotatedParser) result(content string) (annotated, error) {
	pre := p.secs[dirNone]
	if p.cur == dirNone { // plain file: up-only, and every line is a real statement
		if pre.lateNoTx {
			return annotated{}, errLateNoTx
		}
		return annotated{up: content, upNoTx: pre.noTx}, nil
	}
	if pre.sql {
		// goose and sql-migrate don't run SQL placed before the first marker;
		// rather than drop it silently, report it.
		return annotated{}, errPreambleSQL
	}
	up, down := p.secs[dirUp], p.secs[dirDown]
	return annotated{
		up:       strings.Join(up.lines, "\n"),
		down:     strings.Join(down.lines, "\n"),
		upNoTx:   up.noTx || pre.noTx,
		downNoTx: down.noTx || pre.noTx,
	}, nil
}
