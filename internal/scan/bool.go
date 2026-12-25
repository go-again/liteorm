package scan

import (
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
)

// toBool reads a driver value that is not NULL as a bool: a bool; a number, which is true
// when it is not zero, also in the text drivers return a decimal column as; the text
// strconv.ParseBool takes, such as t, TRUE or false; and the bytes 0 and 1 of a BIT(1)
// column. Any other value is an error naming it, since false would be a guess.
func toBool(src any) (bool, error) {
	switch x := src.(type) {
	case bool:
		return x, nil
	case []byte:
		if len(x) == 1 && x[0] <= 1 {
			return x[0] == 1, nil
		}
		return textToBool(string(x))
	case string:
		return textToBool(x)
	}
	switch rv := reflect.ValueOf(src); {
	case rv.CanInt():
		return rv.Int() != 0, nil
	case rv.CanUint():
		return rv.Uint() != 0, nil
	case rv.CanFloat() && !math.IsNaN(rv.Float()):
		return rv.Float() != 0, nil
	}
	return false, fmt.Errorf("liteorm: cannot read %v (%T) as a bool", src, src)
}

func textToBool(s string) (bool, error) {
	if b, err := strconv.ParseBool(s); err == nil {
		return b, nil
	}
	if strings.Trim(s, "+-.0123456789eE") == "" { // no Inf, NaN or hexadecimal number
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f != 0, nil
		}
	}
	return false, fmt.Errorf("liteorm: cannot read %q as a bool", s)
}
