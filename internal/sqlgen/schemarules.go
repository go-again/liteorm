package sqlgen

import "liteorm.org/dialect"

// SchemaRules returns the rules of d, the zero value for a dialect that states none. d has to
// be the dialect of a session: one that wraps it to render a query hides them.
func SchemaRules(d dialect.Dialect) dialect.SchemaRules {
	if r, ok := d.(dialect.SchemaRuler); ok {
		return r.SchemaRules()
	}
	return dialect.SchemaRules{}
}
