// Package plainpath finds the parameters of a DSN in what an opener takes as a plain path.
package plainpath

import (
	"os"
	"regexp"
	"strings"
)

// parameter matches the start of a parameter list, behind its question mark.
var parameter = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// Cut splits name at the question mark that starts a list of parameters, as in
// "app.db?busy_timeout=10000". ok is false when it has none, which every file name without a
// "?name=" is, and one that starts with it. A question mark in the name of a directory that exists starts no list.
func Cut(name string) (path, query string, ok bool) {
	for i := range len(name) {
		if i == 0 || name[i] != '?' || !parameter.MatchString(name[i+1:]) {
			continue
		}
		if j := strings.IndexAny(name[i:], `/\`); j >= 0 {
			if fi, err := os.Stat(name[:i+j]); err == nil && fi.IsDir() {
				continue
			}
		}
		return name[:i], name[i+1:], true
	}
	return name, "", false
}
