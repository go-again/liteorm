package scan

import (
	"fmt"
	"reflect"
)

// RequirePK returns T's primary-key columns in declaration order. When T has
// none it returns the error detail "<op>: type <T> has no primary key", which
// the calling front-end prefixes with its package name.
func RequirePK[T any](op string) ([]string, error) {
	pks := PrimaryKeys[T]()
	if len(pks) == 0 {
		return nil, fmt.Errorf("%s: type %s has no primary key", op, reflect.TypeFor[T]())
	}
	return pks, nil
}
