package coding

import (
	"bytes"
	"testing"
)

func TestGradeGoRepair(t *testing.T) {
	red, e := Test(t.Context(), Baseline)
	if e != nil || red.Exit != 1 {
		t.Fatalf("expected reproduced Go test failure: %+v %v", red, e)
	}
	for _, expr := range []string{"day >= start && day < next", "!(day < start || day >= next)"} {
		candidate := bytes.Replace(Baseline, []byte("day > start && day <= next"), []byte(expr), 1)
		green, e := Test(t.Context(), candidate)
		if e != nil || green.Exit != 0 {
			t.Fatalf("expected passing Go tests: %+v %v", green, e)
		}
	}
	bad := append(append([]byte{}, Baseline...), []byte("\nfunc init() {}\n")...)
	if Safe(bad) {
		t.Fatal("accepted code outside the approved function")
	}
	bad = bytes.Replace(Baseline, []byte("day > start && day <= next"), []byte("other(day)"), 1)
	if Safe(bad) {
		t.Fatal("accepted unapproved function call")
	}
}
