package migrate

import (
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"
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
// among the leading comment lines of its file, before the first statement. In a
// split file it marks that direction only; in a single file it marks both
// directions when it precedes the first section marker, or one direction when
// it sits at the top of that section. The established opt-outs of the other
// formats are honoured too: goose's -- +goose NO TRANSACTION marks both
// directions of its file, and sql-migrate's -- +migrate Up notransaction /
// -- +migrate Down notransaction mark one direction. The result lands in
// [Migration.UpNoTx] / [Migration.DownNoTx]. A liteorm directive placed after a
// statement is an error rather than being silently ignored.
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
			noTx, err := headerNoTx(string(content))
			if err != nil {
				return nil, fmt.Errorf("migrate: %s: %w", e.Name(), err)
			}
			if dir == "up" {
				mig.Up, mig.UpNoTx = string(content), noTx
			} else {
				mig.Down, mig.DownNoTx = string(content), noTx
			}
		default: // single file
			sec, err := splitAnnotated(string(content))
			if err != nil {
				return nil, fmt.Errorf("migrate: %s: %w", e.Name(), err)
			}
			mig.Up, mig.Down = sec.up, sec.down
			mig.UpNoTx, mig.DownNoTx = sec.upNoTx, sec.downNoTx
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

// errLateNoTx reports a no-transaction directive that follows a statement, where
// it can no longer be a header line.
var errLateNoTx = errors.New("-- liteorm:no-transaction must precede the first statement")

// isNoTxDirective reports whether the trimmed, lowercased line t is the
// liteorm no-transaction directive.
func isNoTxDirective(t string) bool {
	body, ok := strings.CutPrefix(t, "--")
	return ok && strings.TrimSpace(body) == "liteorm:no-transaction"
}

// isSQLLine reports whether the trimmed line t carries SQL (is neither blank nor
// a line comment), ending the header region of a file or section.
func isSQLLine(t string) bool { return t != "" && !strings.HasPrefix(t, "--") }

// headerNoTx reports whether a split-format file opts out of the per-step
// transaction via the liteorm directive among its leading comment lines.
func headerNoTx(content string) (bool, error) {
	noTx, sawSQL := false, false
	for ln := range strings.SplitSeq(content, "\n") {
		t := strings.ToLower(strings.TrimSpace(ln))
		switch {
		case isNoTxDirective(t):
			if sawSQL {
				return false, errLateNoTx
			}
			noTx = true
		case isSQLLine(t):
			sawSQL = true
		}
	}
	return noTx, nil
}

// annotated is a single-file migration split into its directions.
type annotated struct {
	up, down         string
	upNoTx, downNoTx bool
}

// splitAnnotated extracts up/down sections from a goose- or sql-migrate-annotated
// file (-- +goose Up / -- +goose Down, also -- +migrate) along with each
// direction's no-transaction flag. A file with no markers is treated as up-only.
func splitAnnotated(content string) (annotated, error) {
	var out annotated
	var ups, downs []string
	section := ""
	seen := false
	fileNoTx := false
	sawSQL := map[string]bool{}
	for ln := range strings.SplitSeq(content, "\n") {
		t := strings.ToLower(strings.TrimSpace(ln))
		switch {
		case strings.HasPrefix(t, "-- +goose up"), strings.HasPrefix(t, "-- +migrate up"):
			section, seen = "up", true
			if strings.HasPrefix(t, "-- +migrate") && hasField(t, "notransaction") {
				out.upNoTx = true
			}
			continue
		case strings.HasPrefix(t, "-- +goose down"), strings.HasPrefix(t, "-- +migrate down"):
			section, seen = "down", true
			if strings.HasPrefix(t, "-- +migrate") && hasField(t, "notransaction") {
				out.downNoTx = true
			}
			continue
		case strings.HasPrefix(t, "-- +goose no transaction"):
			fileNoTx = true // goose applies it to the whole file
			continue
		case strings.HasPrefix(t, "-- +goose statement"):
			continue // statement-boundary hint; our splitter handles statements
		case isNoTxDirective(t):
			if sawSQL[section] {
				return annotated{}, errLateNoTx
			}
			switch section {
			case "":
				fileNoTx = true
			case "up":
				out.upNoTx = true
			case "down":
				out.downNoTx = true
			}
		case isSQLLine(t):
			sawSQL[section] = true
		}
		switch section {
		case "up":
			ups = append(ups, ln)
		case "down":
			downs = append(downs, ln)
		}
	}
	if !seen { // plain file: up-only
		return annotated{up: content, upNoTx: fileNoTx}, nil
	}
	if fileNoTx {
		out.upNoTx, out.downNoTx = true, true
	}
	out.up, out.down = strings.Join(ups, "\n"), strings.Join(downs, "\n")
	return out, nil
}

// hasField reports whether the whitespace-separated line t contains word.
func hasField(t, word string) bool {
	return slices.Contains(strings.Fields(t), word)
}
