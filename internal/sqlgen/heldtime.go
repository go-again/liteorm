package sqlgen

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// HeldTime, a method of every dialect whose columns round the times they are given, returns
// the last time that a column declared with sqlType holds and that isn't after t, as it is
// read back. It returns t for a type that holds no instant, such as one of a date alone.

func (postgresDialect) HeldTime(sqlType string, t time.Time) time.Time {
	switch name, rest := cutWord(sqlType); strings.ToLower(name) {
	case "timestamp", "timestamptz":
		return keepDigits(t, rest, 6, 6)
	}
	return t
}

func (mysqlDialect) HeldTime(sqlType string, t time.Time) time.Time {
	switch name, rest := cutWord(sqlType); strings.ToLower(name) {
	case "datetime", "timestamp":
		return keepDigits(t, rest, 0, 6)
	}
	return t
}

func (mssqlDialect) HeldTime(sqlType string, t time.Time) time.Time {
	switch name, rest := cutWord(sqlType); strings.ToLower(name) {
	case "datetime2", "datetimeoffset":
		return keepDigits(t, rest, 7, 7)
	case "datetime":
		// It counts in 300ths of a second, and the driver reads them as milliseconds.
		whole := t.Truncate(time.Second)
		ticks := t.Sub(whole) * 300 / time.Second
		return whole.Add(time.Duration(math.Round(float64(ticks)/0.3)) * time.Millisecond)
	case "smalldatetime":
		return t.Truncate(time.Minute)
	}
	return t
}

// keepDigits returns t cut to the digits of a second that rest, what follows the name of a
// type, starts with in parentheses: without them to those of the type by default, and never
// to more than most.
func keepDigits(t time.Time, rest string, byDefault, most int) time.Time {
	digits := byDefault
	if in, ok := strings.CutPrefix(rest, "("); ok {
		in, _, _ = strings.Cut(in, ")")
		n, err := strconv.Atoi(strings.TrimSpace(in))
		if err != nil || n < 0 {
			return t
		}
		digits = min(n, most)
	}
	step := time.Second
	for range digits {
		step /= 10
	}
	return t.Truncate(step)
}
