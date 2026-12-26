package scan

import (
	"fmt"
	"reflect"
)

// PairsInto reads the rows of a result that holds the columns of a model twice, such as a
// row before and after an UPDATE, and appends a value for each to the slice that out points
// to, whose element is a struct of two fields of the model's type. Columns are told apart
// by position, as both halves have the same names. Each half reads as a row of AllInto
// does, in mode. It stops at the first error, and closes rows.
func PairsInto(rows Rows, out any, mode Mode) error {
	defer func() { _ = rows.Close() }()
	v := reflect.ValueOf(out).Elem()
	t := v.Type().Elem().Field(0).Type
	p := planForType(t)
	c, err := p.cursor(rows, Mode{NullAsZero: mode.NullAsZero})
	if err != nil {
		return err
	}
	half := len(c.cols) / 2
	if len(c.cols) != 2*half {
		return fmt.Errorf("liteorm: a pair of %s is read from two equal halves of a row, but the result has %d columns", t, len(c.cols))
	}
	if c.mismatch = p.mismatch(c.cols[:half], mode.Check); c.mismatch == nil {
		c.mismatch = p.mismatch(c.cols[half:], mode.Check)
	}
	for n := v.Len(); c.next(); n++ {
		v.Grow(1)
		v.SetLen(n + 1)
		pair := v.Index(n)
		for i := range c.cols {
			side := 0
			if i >= half {
				side = 1
			}
			c.bind(i, pair.Field(side))
		}
		if err := c.read(); err != nil {
			return err
		}
	}
	return c.err()
}
