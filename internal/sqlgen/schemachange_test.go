package sqlgen

import (
	"testing"

	"liteorm.org/dialect"
)

// Programs of different versions that share a database exclude each other only while
// they take the same lock, so the names of the locks must not change.
func TestMySQLLockNames(t *testing.T) {
	for _, c := range []struct {
		server MySQLServer
		hash   string
	}{
		{MySQLServer{}, "MD5(COALESCE(DATABASE(), ''))"},
		{MySQLServer{NoMD5: true}, "LEFT(SHA2(COALESCE(DATABASE(), ''), 256), 32)"},
	} {
		d := MySQLFor(c.server)
		schema, migrate := d.(dialect.SchemaChangeLocker), d.(dialect.MigrationLocker)
		for got, want := range map[string]string{
			schema.LockSchemaChangesSQL():       "SELECT COALESCE(GET_LOCK(CONCAT('liteorm.schema.', " + c.hash + "), 31536000), 0)",
			schema.UnlockSchemaChangesSQL():     "DO RELEASE_LOCK(CONCAT('liteorm.schema.', " + c.hash + "))",
			migrate.TryLockMigrationsSQL(true):  "SELECT COALESCE(GET_LOCK(CONCAT('liteorm.migrate.', " + c.hash + "), 0), 0)",
			migrate.TryLockMigrationsSQL(false): "SELECT COALESCE(GET_LOCK(CONCAT('liteorm.migrate.', " + c.hash + "), 0), 0)",
			migrate.UnlockMigrationsSQL():       "DO RELEASE_LOCK(CONCAT('liteorm.migrate.', " + c.hash + "))",
		} {
			if got != want {
				t.Errorf("%+v: %s, want %s", c.server, got, want)
			}
		}
	}
}
