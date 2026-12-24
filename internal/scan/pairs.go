package scan

import (
	"fmt"
	"reflect"
)

// Pairs collects the rows of a result that holds the columns of T twice, such as
// a row before and after an UPDATE, and returns pair of the two values for each.
// Columns are told apart by position, as both halves have the same names. Each
// half reads as a row of All does, under check. It returns no pairs with an
// error, and closes rows.
func Pairs[T, P any](rows Rows, check Check, pair func(first, second T) P) ([]P, error) {
	defer func() { _ = rows.Close() }()
	p := planFor[T]()
	c, err := p.cursor(rows, CheckNone)
	if err != nil {
		return nil, err
	}
	half := len(c.cols) / 2
	if len(c.cols) != 2*half {
		return nil, fmt.Errorf("liteorm: a pair of %s is read from two equal halves of a row, but the result has %d columns", p.typ, len(c.cols))
	}
	if c.mismatch = p.mismatch(c.cols[:half], check); c.mismatch == nil {
		c.mismatch = p.mismatch(c.cols[half:], check)
	}
	var out []P
	for c.next() {
		var v [2]T
		for i, col := range c.cols {
			side := 0
			if i >= half {
				side = 1
			}
			c.dest[i] = p.dest(reflect.ValueOf(&v[side]).Elem(), col, &c.skip)
		}
		if err := rows.Scan(c.dest...); err != nil {
			return nil, err
		}
		out = append(out, pair(v[0], v[1]))
	}
	if err := c.err(); err != nil {
		return nil, err
	}
	return out, nil
}
