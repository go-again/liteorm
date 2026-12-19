package sqlgen

import "testing"

func TestRowsPerInsert(t *testing.T) {
	cases := []struct{ requested, total, cols, want int }{
		{0, 1000, 10, 90},
		{1000, 1000, 10, 90},
		{50, 1000, 10, 50},
		{0, 20, 10, 20},
		{-1, 20, 10, 20},
		{0, 1000, 0, 900},
		{0, 5, 2000, 1},
		{0, 0, 3, 1},
	}
	for _, c := range cases {
		if got := RowsPerInsert(c.requested, c.total, c.cols); got != c.want {
			t.Errorf("RowsPerInsert(%d, %d, %d) = %d, want %d", c.requested, c.total, c.cols, got, c.want)
		}
	}
}
