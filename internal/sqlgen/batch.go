package sqlgen

// MaxBindArgs is the number of bind arguments a generated multi-row statement
// stays at or under. It sits below the lowest backend limit (SQL Server accepts
// 2100 parameters per statement) with room for the arguments of other clauses.
const MaxBindArgs = 900

// RowsPerInsert returns how many rows of cols columns each multi-row INSERT
// carries when inserting total rows in batches of requested: requested, or total
// when requested <= 0, capped so one statement binds at most MaxBindArgs values,
// and never less than one row.
func RowsPerInsert(requested, total, cols int) int {
	if requested <= 0 {
		requested = total
	}
	return max(1, min(requested, MaxBindArgs/max(1, cols)))
}
