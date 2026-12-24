package conformance_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"liteorm.org/orm"
)

type sjDoc struct {
	ID        int64
	DeletedAt *time.Time `orm:"deleted_at,soft_delete" json:"deleted_at"`
}

func (sjDoc) TableName() string { return "sj_docs" }

// TestSoftDeletePointerJSON: a *time.Time soft-delete field marshals to null while the
// row is live and to the time of its deletion afterwards, in the model passed to a
// write and in one read back.
func TestSoftDeletePointerJSON(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			drop := func() { execAll(t, b.db, "DROP TABLE IF EXISTS sj_docs") }
			drop()
			t.Cleanup(drop)
			if err := orm.AutoMigrate[sjDoc](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			repo := orm.NewRepo[sjDoc](b.db)
			doc := &sjDoc{}
			check := func(step string, deleted bool) {
				t.Helper()
				read, err := repo.IncludeDeleted().Get(ctx, doc.ID)
				if err != nil {
					t.Fatalf("%s: %v", step, err)
				}
				for who, d := range map[string]*sjDoc{"written": doc, "read": &read} {
					text, err := json.Marshal(d)
					if err != nil {
						t.Fatal(err)
					}
					var got struct {
						DeletedAt json.RawMessage `json:"deleted_at"`
					}
					if err := json.Unmarshal(text, &got); err != nil {
						t.Fatal(err)
					}
					if !deleted {
						if string(got.DeletedAt) != "null" {
							t.Errorf("%s, %s model: %s, want null", step, who, text)
						}
						continue
					}
					var at time.Time
					if err := json.Unmarshal(got.DeletedAt, &at); err != nil || time.Since(at).Abs() > time.Hour {
						t.Errorf("%s, %s model: %s, want the time of the delete", step, who, text)
					}
				}
			}
			if err := repo.Create(ctx, doc); err != nil {
				t.Fatal(err)
			}
			check("created", false)
			if err := repo.Delete(ctx, doc); err != nil {
				t.Fatal(err)
			}
			check("deleted", true)
			if err := repo.Restore(ctx, doc); err != nil {
				t.Fatal(err)
			}
			check("restored", false)
		})
	}
}
