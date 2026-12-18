package migrate

import (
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
// marker (SQL in a goose preamble before the marker is not run and does not
// count as a statement), or one direction when it sits at the top of that
// section. The established opt-outs of the other formats are honoured too:
// goose's -- +goose NO TRANSACTION marks both directions of its file, and
// sql-migrate's -- +migrate Up notransaction / -- +migrate Down notransaction
// mark one direction. Annotations are read the way goose reads them: "--+goose"
// and "-- +goose" alike, any whitespace between words, any case. The result
// lands in [Migration.UpNoTx] / [Migration.DownNoTx].
//
// Directives are strict, so a typo can't silently drop the opt-out: any
// "-- liteorm:" comment line other than the known directive is an error (text
// may follow the directive only after whitespace and "--", as a comment), and
// so is a directive placed after a statement.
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
		out = append(out, *m)
	}
	slices.SortFunc(out, func(a, b Migration) int {
		return int(a.Version) - int(b.Version)
	})
	return out, nil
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
// block-comment state from one line to the next.
type lineScanner struct{ inBlock bool }

// scan classifies one line. When the line is a line comment (its first content
// is "--", outside any block comment) it returns the comment body (the text
// after "--") and isComment. Otherwise sql reports whether the line carries
// anything outside comments; quoted text is skipped so comment markers inside a
// literal don't open a comment.
func (s *lineScanner) scan(line string) (body string, isComment, sql bool) {
	if t := strings.TrimSpace(line); !s.inBlock && strings.HasPrefix(t, "--") {
		return t[2:], true, false
	}
	for i := 0; i < len(line); {
		if s.inBlock {
			j := strings.Index(line[i:], "*/")
			if j < 0 {
				return "", false, sql
			}
			i, s.inBlock = i+j+2, false
			continue
		}
		switch c := line[i]; {
		case c == ' ' || c == '\t' || c == '\r':
			i++
		case strings.HasPrefix(line[i:], "--"):
			return "", false, sql
		case strings.HasPrefix(line[i:], "/*"):
			i, s.inBlock = i+2, true
		case c == '\'' || c == '"' || c == '`':
			sql = true
			j := strings.IndexByte(line[i+1:], c)
			if j < 0 {
				return "", false, sql
			}
			i += j + 2
		default:
			sql = true
			i++
		}
	}
	return "", false, sql
}

// splitFileNoTx reports whether a split-format file opts out of the per-step
// transaction via the liteorm directive before its first statement.
func splitFileNoTx(content string) (bool, error) {
	var sc lineScanner
	noTx, sawSQL := false, false
	for ln := range strings.SplitSeq(content, "\n") {
		body, isComment, sql := sc.scan(ln)
		if !isComment {
			sawSQL = sawSQL || sql
			continue
		}
		directive, err := parseDirective(body)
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
// covers both directions (SQL in that preamble is not run, so it does not count
// as a statement); one at the top of a section covers that direction.
func splitAnnotated(content string) (annotated, error) {
	var out annotated
	var sc lineScanner
	var ups, downs []string
	section := ""
	seen, fileNoTx, preambleLate := false, false, false
	sawSQL := map[string]bool{}
	for ln := range strings.SplitSeq(content, "\n") {
		body, isComment, sql := sc.scan(ln)
		if isComment {
			switch ann, noTx := parseAnnotation(body); ann {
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
			directive, err := parseDirective(body)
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
		} else if sql {
			sawSQL[section] = true
		}
		switch section {
		case "up":
			ups = append(ups, ln)
		case "down":
			downs = append(downs, ln)
		}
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
