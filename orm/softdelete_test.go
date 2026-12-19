package orm

import (
	"database/sql"
	"strings"
	"testing"
	"time"
)

type sdPlainTime struct {
	ID        int64
	DeletedAt time.Time `orm:"deleted_at,soft_delete"`
}

type sdGormPlainTime struct {
	ID        int64
	DeletedAt time.Time `gorm:"index;softDelete"`
}

type sdString struct {
	ID        int64
	DeletedAt *string `orm:"deleted_at,soft_delete"`
}

type sdNullInt struct {
	ID        int64
	DeletedAt sql.NullInt64 `orm:"deleted_at,soft_delete"`
}

type sdCodec struct {
	ID        int64
	DeletedAt *time.Time `orm:"deleted_at,soft_delete,codec:unixtime"`
}

type sdNullTime struct {
	ID        int64
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

type sdPtrTime struct {
	ID        int64
	DeletedAt *time.Time `orm:"deleted_at,soft_delete"`
}

type sdNullGeneric struct {
	ID        int64
	DeletedAt sql.Null[time.Time] `gorm:"softDelete"`
}

// A soft-delete field must be a nullable time: NULL marks a live row, so a type
// whose zero value is not NULL would make every new row read as deleted.
func TestSoftDeleteFieldType(t *testing.T) {
	for name, s := range map[string]func() (*Schema, error){
		"sql.NullTime":        SchemaOf[sdNullTime],
		"*time.Time":          SchemaOf[sdPtrTime],
		"sql.Null[time.Time]": SchemaOf[sdNullGeneric],
	} {
		t.Run(name, func(t *testing.T) {
			sc, err := s()
			if err != nil {
				t.Fatal(err)
			}
			if sc.SoftDelete == nil || sc.SoftDelete.Column != "deleted_at" {
				t.Errorf("SoftDelete = %+v, want the deleted_at field", sc.SoftDelete)
			}
		})
	}
	for name, s := range map[string]func() (*Schema, error){
		"time.Time":      SchemaOf[sdPlainTime],
		"gorm time.Time": SchemaOf[sdGormPlainTime],
		"*string":        SchemaOf[sdString],
		"sql.NullInt64":  SchemaOf[sdNullInt],
	} {
		t.Run(name, func(t *testing.T) {
			_, err := s()
			if err == nil {
				t.Fatal("err = nil, want a schema error")
			}
			for _, want := range []string{"DeletedAt", "sql.NullTime", "*time.Time", "sql.Null[time.Time]"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not name %q", err, want)
				}
			}
		})
	}
}

// The soft-delete column is written and filtered raw (a NULL test, a bound
// deletion time), so a codec on it is a schema error.
func TestSoftDeleteFieldCodec(t *testing.T) {
	_, err := SchemaOf[sdCodec]()
	if err == nil || !strings.Contains(err.Error(), "DeletedAt") || !strings.Contains(err.Error(), "codec") {
		t.Fatalf("err = %v, want a schema error naming DeletedAt and the codec", err)
	}
}
