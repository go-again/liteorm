package migrate

import (
	"strings"
	"testing"
)

// FuzzSplitAnnotated checks that splitAnnotated returns what the reference
// returns, result and error alike, for any input.
func FuzzSplitAnnotated(f *testing.F) {
	for _, seed := range []string{
		"",
		"CREATE TABLE t (id int);",
		"-- liteorm:no-transaction\nCREATE INDEX CONCURRENTLY i ON t (id);",
		"CREATE TABLE t (id int);\n-- liteorm:no-transaction\n",
		"-- +goose Up\nCREATE TABLE t (id int);\n-- +goose Down\nDROP TABLE t;\n",
		"SELECT 1;\n-- +goose Up\nSELECT 2;\n",
		"-- +goose NO TRANSACTION\n-- +goose Up\nSELECT 1;\n-- +goose Down\nSELECT 2;",
		"-- +migrate Up notransaction\nSELECT 1;\n-- +migrate Down\n-- liteorm:no-transaction\nSELECT 2;",
		"-- +goose Up\nSELECT 1;\n-- liteorm:no-transaction\n",
		"-- +goose Up\n-- +goose StatementBegin\nCREATE FUNCTION f() AS $$ SELECT ';\n-- liteorm:bogus\n'; $$;\n-- +goose StatementEnd\n",
		"-- liteorm:bogus\n",
		"/* -- liteorm:no-transaction */\n-- +goose Up\n'unterminated\n-- +goose Down\nSELECT 1;",
		"--+GOOSE   up\nSELECT 1;\n-- liteorm:no-transaction -- trailing\n",
		"-- liteorm:no-transaction\nSELECT 1;\n-- +goose Up\nSELECT 2;",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, content string) {
		got, gotErr := splitAnnotated(content)
		want, wantErr := splitAnnotatedReference(content)
		if got != want || (gotErr == nil) != (wantErr == nil) || (gotErr != nil && gotErr.Error() != wantErr.Error()) {
			t.Fatalf("splitAnnotated(%q) = %+v, %v; reference = %+v, %v", content, got, gotErr, want, wantErr)
		}
	})
}

// splitAnnotatedReference is a flag-based implementation of splitAnnotated's
// contract, the oracle FuzzSplitAnnotated checks splitAnnotated against.
func splitAnnotatedReference(content string) (annotated, error) {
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
