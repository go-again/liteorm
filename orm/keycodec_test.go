package orm

import (
	"context"
	"strings"
	"testing"

	"liteorm.org/codec"
	"liteorm.org/internal/sqlgen"
)

type (
	kyGob struct {
		ID map[string]string `orm:"id,pk,codec:gob"`
	}
	kyCustom struct {
		ID string `orm:"id,pk,codec:kyplain"`
	}
	kyAuto struct {
		ID int64 `orm:"id,pk,autoincrement,codec:json"`
	}
	kyMarked struct {
		ID    string `orm:"id,pk,codec:kymarked"`
		Count int    `orm:"count,codec:gob"`
	}
	kyInt struct {
		ID int64 `orm:"id,pk,codec:json"`
	}

	kyRoot struct {
		ID   []byte  `orm:"id,pk,codec:json"`
		Kids []kyKid `orm:"fk:root_id"`
		Kid  *kyKid  `orm:"fk:root_id"`
	}
	kyKid struct {
		ID     int64
		RootID []byte
	}
	kyChild struct {
		ID     int64
		RootID string `orm:"root_id,codec:kyplain"`
		Root   *kyKey `orm:"fk:root_id"`
	}
	kyKey struct {
		ID string `orm:"id,pk,codec:json"`
	}

	kyOwner struct {
		ID   int64
		Pets []kyPet `orm:"fk:owner_id"`
	}
	kyPet struct {
		ID      int64
		OwnerID int64 `orm:"owner_id,codec:gob"`
	}
)

func init() {
	plain := func(s string) (string, error) { return s, nil }
	codec.Register("kyplain", codec.Func(plain, plain))
	codec.Register("kymarked", codec.MarkDeterministic(codec.Func(plain, plain)))
}

// TestKeyCodecRules: a codec on a primary key has to say it is deterministic, and the
// foreign keys that refer to the key have it too.
func TestKeyCodecRules(t *testing.T) {
	for _, tt := range []struct {
		name  string
		check func() error
		want  []string // parts of the error, none for no error
	}{
		{"gob", schemaErr[kyGob], []string{"ID", `codec "gob"`, "codec.Deterministic"}},
		{"a codec that doesn't say", schemaErr[kyCustom], []string{"ID", `codec "kyplain"`, "codec.Deterministic"}},
		{"auto-increment", schemaErr[kyAuto], []string{"ID", "auto-increment", `codec "json"`}},
		{"a codec marked deterministic", schemaErr[kyMarked], nil},
		{"json", schemaErr[kyKey], nil},
		{"has-many without the codec", schemaErr[kyRoot], []string{"kyRoot.Kids", "kyRoot.ID", "kyKid.RootID needs codec:json"}},
		{"belongs-to with another codec", schemaErr[kyChild], []string{"kyChild.Root", "kyKey.ID", "kyChild.RootID needs codec:json"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.check()
			if (err == nil) != (len(tt.want) == 0) {
				t.Fatalf("err = %v, want an error with %q", err, tt.want)
			}
			for _, part := range tt.want {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("err = %v, want it to name %q", err, part)
				}
			}
		})
	}
	s, err := SchemaOf[kyInt]()
	if err != nil || s.PK.AutoIncrement {
		t.Errorf("an integer key with a codec: %v, auto-increment %v; want a key the program assigns", err, s != nil && s.PK.AutoIncrement)
	}
}

func schemaErr[T any]() error { _, err := SchemaOf[T](); return err }

// TestForeignKeyCodec: a relation can't compare a foreign key whose codec doesn't say it is
// deterministic, and says so instead of finding nothing.
func TestForeignKeyCodec(t *testing.T) {
	sess := &recordSession{d: sqlgen.SQLite}
	err := Load[kyOwner, kyPet](context.Background(), sess, []kyOwner{{ID: 1}}, "Pets")
	if err == nil || !strings.Contains(err.Error(), "owner_id") || !strings.Contains(err.Error(), "codec.Deterministic") {
		t.Errorf("Load: %v, want an error naming owner_id", err)
	}
	if len(sess.stmts) != 0 {
		t.Errorf("Load ran %q", sess.stmts)
	}
}
