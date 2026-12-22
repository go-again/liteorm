package migrate

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// WritePair writes a golang-migrate-style migration pair into dir:
//
//	<version>_<slug>.up.sql
//	<version>_<slug>.down.sql
//
// version is zero-padded to at least six digits; slug is name lowercased with
// runs of non-alphanumeric characters collapsed to single underscores. The files
// are exactly the split format [Load] reads back, so a migration generated from
// a model diff (orm.GenerateMigration) drops straight into the runner an adopter
// already uses. dir is created if missing.
//
// WritePair never overwrites: when either file exists it returns an error naming
// it, which matches [io/fs.ErrExist], and leaves both as they were, since the
// migration may already be applied somewhere. To regenerate a migration that is
// not, delete its files first.
//
// An empty up is an error. An empty down is written as a single comment that
// marks the step irreversible; [Load] reads a down file with no statements as an
// empty [Migration.Down], so [Migrator.Rollback] refuses to roll the step back.
func WritePair(dir string, version uint64, name, up, down string) (upPath, downPath string, err error) {
	if strings.TrimSpace(up) == "" {
		return "", "", fmt.Errorf("migrate: WritePair: empty up migration for %q", name)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", err
	}
	prefix := fmt.Sprintf("%06d_%s", version, slugify(name))
	upPath = filepath.Join(dir, prefix+".up.sql")
	downPath = filepath.Join(dir, prefix+".down.sql")
	if strings.TrimSpace(down) == "" {
		down = "-- (irreversible: no down migration)"
	}
	if err := writeNew(upPath, up); err != nil {
		return "", "", err
	}
	if err := writeNew(downPath, down); err != nil {
		_ = os.Remove(upPath) // written just now: leave no half of a pair
		return "", "", err
	}
	return upPath, downPath, nil
}

// writeNew writes text to a file that must not exist yet. It removes the file
// again when writing it fails.
func writeNew(path, text string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("migrate: WritePair: refusing to overwrite an existing migration file: %w", err)
	}
	if err != nil {
		return err
	}
	_, err = f.WriteString(withTrailingNewline(text))
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(path)
	}
	return err
}

// slugify lowercases s and collapses non-alphanumeric runs to single
// underscores, so the result is a valid, readable migration-name segment. An
// empty result falls back to "migration".
func slugify(s string) string {
	var b strings.Builder
	underscore := false
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			underscore = false
		} else if !underscore {
			b.WriteByte('_')
			underscore = true
		}
	}
	out := strings.Trim(b.String(), "_")
	if out == "" {
		return "migration"
	}
	return out
}

func withTrailingNewline(s string) string {
	if strings.HasSuffix(s, "\n") {
		return s
	}
	return s + "\n"
}
