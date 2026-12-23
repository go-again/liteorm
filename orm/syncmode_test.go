package orm_test

import (
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/orm"
)

// TestSyncModeString: each SyncMode prints as its tag token, the triggers and
// hooks tokens being the dialect's search sync tokens.
func TestSyncModeString(t *testing.T) {
	for m, want := range map[orm.SyncMode]string{
		orm.SyncAuto:     "auto",
		orm.SyncTriggers: dialect.SearchSyncTriggers.String(),
		orm.SyncHooks:    dialect.SearchSyncHooks.String(),
		orm.SyncMode(9):  "SyncMode(9)",
		orm.SyncMode(-1): "SyncMode(-1)",
	} {
		if got := m.String(); got != want {
			t.Errorf("SyncMode(%d).String() = %q, want %q", int(m), got, want)
		}
	}
}

type syncTagAuto struct {
	ID  int64
	Emb []float32 `orm:"-" vec:"dim=4;sync=auto"`
}

type syncTagTriggers struct {
	ID  int64
	Emb []float32 `orm:"-" vec:"dim=4;sync=triggers"`
}

type syncTagHooks struct {
	ID  int64
	Emb []float32 `orm:"-" vec:"dim=4;sync=hooks"`
}

type syncTagTrigger struct {
	ID  int64
	Emb []float32 `orm:"-" vec:"dim=4;sync=trigger"`
}

type syncTagHook struct {
	ID  int64
	Emb []float32 `orm:"-" vec:"dim=4;sync=hook"`
}

// TestSyncModeTagTokens: a sync tag value is read back as the SyncMode whose
// String it is, and the singular spellings trigger and hook are schema errors.
func TestSyncModeTagTokens(t *testing.T) {
	for _, c := range []struct {
		fetch func() (*orm.Schema, error)
		want  orm.SyncMode
	}{
		{orm.SchemaOf[syncTagAuto], orm.SyncAuto},
		{orm.SchemaOf[syncTagTriggers], orm.SyncTriggers},
		{orm.SchemaOf[syncTagHooks], orm.SyncHooks},
	} {
		s, err := c.fetch()
		if err != nil {
			t.Fatalf("%s: %v", c.want, err)
		}
		if len(s.SearchIndexes) != 1 || s.SearchIndexes[0].Sync != c.want {
			t.Errorf("%s: search indexes = %+v", c.want, s.SearchIndexes)
		}
	}
	mustSchemaErr(t, orm.SchemaOf[syncTagTrigger], `unknown sync mode "trigger"`)
	mustSchemaErr(t, orm.SchemaOf[syncTagHook], `unknown sync mode "hook"`)
}
