package lob

// StoreCacheLen reports how many entries the package-level store cache holds.
func StoreCacheLen() int {
	n := 0
	storeCache.Range(func(_, _ any) bool { n++; return true })
	return n
}
