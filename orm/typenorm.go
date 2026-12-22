package orm

import "liteorm.org/dialect"

// typeChanged reports whether a live column's type differs from the model's,
// comparing the dialect's canonical forms ([dialect.ColumnTypeCanonicalizer]) of
// the type liteorm's DDL emits and the type the catalog reports. It is
// conservative: an unrecognized type on either side, or a dialect that cannot
// canonicalize types, yields false (no change), because a missed change is a
// safe reviewable no-op while a false positive churns migrations. Size and
// precision are ignored, so it detects type changes (int → text), not width
// changes (varchar(100) → varchar(255)), except where the dialect's canonical
// form keeps them (MySQL keeps fractional-seconds precision, so datetime →
// datetime(6) is a change, and tells the BLOB sizes apart).
func typeChanged(d dialect.Dialect, dbType, modelType string) bool {
	c, ok := d.(dialect.ColumnTypeCanonicalizer)
	if !ok {
		return false
	}
	a, ka := c.CanonicalColumnType(dbType)
	b, kb := c.CanonicalColumnType(modelType)
	if !ka || !kb {
		return false
	}
	return a != b
}
