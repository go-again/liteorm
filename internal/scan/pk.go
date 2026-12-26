package scan

import (
	"fmt"
	"reflect"
)

// RequirePK returns T's primary-key columns in declaration order. When T has
// none it returns the error detail "<op>: type <T> has no primary key", which
// the calling front-end prefixes with its package name.
func RequirePK(t reflect.Type, op string) ([]string, error) {
	pks := PrimaryKeysOf(t)
	if len(pks) == 0 {
		return nil, fmt.Errorf("%s: type %s has no primary key", op, t)
	}
	return pks, nil
}
