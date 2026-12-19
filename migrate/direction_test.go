package migrate

import "testing"

// A file name gives its direction: up and down for a split file, none for a
// single file.
func TestParseNameDirection(t *testing.T) {
	for file, want := range map[string]direction{
		"001_init.up.sql":   dirUp,
		"001_init.down.sql": dirDown,
		"001_init.sql":      dirNone,
	} {
		_, name, dir, ok := parseName(file)
		if !ok || name != "init" || dir != want {
			t.Errorf("parseName(%q) = %q, %v, %v; want init, %v", file, name, dir, ok, want)
		}
	}
	if _, _, _, ok := parseName("init.sql"); ok {
		t.Error("parseName accepted a file name without a version")
	}
}

func TestDirectionString(t *testing.T) {
	for d, want := range map[direction]string{dirNone: "", dirUp: "up", dirDown: "down"} {
		if got := d.String(); got != want {
			t.Errorf("direction(%d).String() = %q, want %q", d, got, want)
		}
	}
}

// A step's body, flag, flag field and file are those of its direction.
func TestMigrationDirectionAccessors(t *testing.T) {
	m := Migration{Up: "u", Down: "d", UpNoTx: true, upFile: "1_a.up.sql", downFile: "1_a.down.sql"}
	if m.body(dirUp) != "u" || !m.noTx(dirUp) || dirUp.noTxField() != "UpNoTx" || m.file(dirUp) != "1_a.up.sql" {
		t.Error("up accessors")
	}
	if m.body(dirDown) != "d" || m.noTx(dirDown) || dirDown.noTxField() != "DownNoTx" || m.file(dirDown) != "1_a.down.sql" {
		t.Error("down accessors")
	}
}
