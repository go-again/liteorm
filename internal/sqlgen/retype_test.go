package sqlgen

import (
	"database/sql"
	"testing"
)

func TestRetypeMySQL(t *testing.T) {
	const create = "CREATE TABLE `a (b` (\n" +
		"  `x``y` varchar(9) DEFAULT 'a, b' COMMENT 'it''s \\' `z` int, ',\n" +
		"  `z` enum('a,b','c)') COLLATE utf8mb4_bin NOT NULL DEFAULT 'c)',\n" +
		"  `doc` json DEFAULT NULL,\n" +
		"  `n` int unsigned zerofill NOT NULL /*!80023 INVISIBLE */,\n" +
		"  `at` timestamp NULL DEFAULT NULL ON UPDATE CURRENT_TIMESTAMP,\n" +
		"  KEY `key` (`z`),\n  CONSTRAINT `c` CHECK ((`z` > 1))\n) ENGINE=InnoDB COMMENT='`late` int'"
	d := mysqlDialect{}
	for _, c := range []struct{ column, newType, want, undo string }{
		{"x`y", "LONGTEXT", "LONGTEXT DEFAULT ('a, b') COMMENT 'it''s \\' `z` int, '", "varchar(9) DEFAULT 'a, b' COMMENT 'it''s \\' `z` int, '"},
		{"Z", "varchar(3)", "varchar(3) COLLATE utf8mb4_bin NOT NULL DEFAULT 'c)'", "enum('a,b','c)') COLLATE utf8mb4_bin NOT NULL DEFAULT 'c)'"},
		{"z", "BLOB", "BLOB NOT NULL DEFAULT ('c)')", "enum('a,b','c)') COLLATE utf8mb4_bin NOT NULL DEFAULT 'c)'"},
		{"z", "text collate utf8mb4_german2_ci", "text collate utf8mb4_german2_ci NOT NULL DEFAULT ('c)')", "enum('a,b','c)') COLLATE utf8mb4_bin NOT NULL DEFAULT 'c)'"},
		{"doc", "LONGTEXT", "LONGTEXT DEFAULT NULL", "json DEFAULT NULL"},
		{"n", "BIGINT", "BIGINT NOT NULL /*!80023 INVISIBLE */", "int unsigned zerofill NOT NULL /*!80023 INVISIBLE */"},
		{"at", "DATETIME(6)", "DATETIME(6) NULL DEFAULT NULL ON UPDATE CURRENT_TIMESTAMP(6)", "timestamp NULL DEFAULT NULL ON UPDATE CURRENT_TIMESTAMP"},
	} {
		prefix := d.AlterColumnTypeSQL("a (b", c.column, "")
		stmt, undo, ok := d.RetypeSQL("a (b", c.column, c.newType, []sql.NullString{{}, {String: create, Valid: true}})
		if !ok || stmt != prefix+c.want || undo != prefix+c.undo {
			t.Errorf("%s:\n got %s\n and %s\nwant %s\n and %s", c.column, stmt, undo, prefix+c.want, prefix+c.undo)
		}
	}
	for _, column := range []string{"late", "key", "c", "KEY", "nope"} {
		if stmt, _, ok := d.RetypeSQL("a (b", column, "INT", []sql.NullString{{}, {String: create, Valid: true}}); ok {
			t.Errorf("%s, which is no column: %s", column, stmt)
		}
	}
	quoted := []sql.NullString{{}, {String: "CREATE TABLE \"t\" (\n  \"a\" int NOT NULL\n)", Valid: true}}
	if stmt, _, _ := d.RetypeSQL("t", "a", "BIGINT", quoted); stmt != "ALTER TABLE `t` MODIFY COLUMN `a` BIGINT NOT NULL" {
		t.Errorf("under ANSI_QUOTES: %s", stmt)
	}
}
