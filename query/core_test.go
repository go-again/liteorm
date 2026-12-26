package query

// buildSQL returns the statement that the terminals of b would run.
func (b *SelectBuilder[T]) buildSQL() (string, []any, error) { return b.core.buildSQL() }
