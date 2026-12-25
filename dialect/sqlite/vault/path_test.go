package vault_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"liteorm.org/dialect/sqlite/vault"
)

// TestOpenPathWithParameters: a path with the parameters of a DSN is refused, not opened as a
// new container of that name.
func TestOpenPathWithParameters(t *testing.T) {
	name := filepath.Join(t.TempDir(), "w.db?_busy_timeout=1")
	_, live := vault.Open(t.Context(), name)
	_, snapshot := vault.OpenSnapshot(t.Context(), name)
	for want, err := range map[string]error{"OpenConfig": live, "OpenSnapshotConfig": snapshot} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v, want an error that names %s", err, want)
		}
	}
	if es, err := os.ReadDir(filepath.Dir(name)); err != nil || len(es) != 0 {
		t.Errorf("the refused opens left %v, %v", es, err)
	}
}
