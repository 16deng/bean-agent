package ledger

import "testing"

func TestInMonth(t *testing.T) {
	tests := []struct {
		name             string
		day, start, next int
		want             bool
	}{
		{"first_day", 31, 31, 62, true}, {"next_month", 62, 31, 62, false},
		{"last_day", 61, 31, 62, true}, {"before", 30, 31, 62, false},
		{"inside", 40, 31, 62, true}, {"empty", 31, 31, 31, false},
		{"reversed", 31, 62, 31, false}, {"negative_days", -3, -3, 2, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := InMonth(tt.day, tt.start, tt.next); got != tt.want {
				t.Errorf("InMonth(%d,%d,%d) = %v, want %v", tt.day, tt.start, tt.next, got, tt.want)
			}
		})
	}
}
func TestRangeProperties(t *testing.T) {
	for start := -4; start < 5; start++ {
		for next := -4; next < 5; next++ {
			for day := -5; day <= 5; day++ {
				if got, want := InMonth(day, start, next), start <= day && day < next; got != want {
					t.Fatalf("range %d..%d, day %d: got %v, want %v", start, next, day, got, want)
				}
			}
		}
	}
}
