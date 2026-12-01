package money

import (
	"math"
	"testing"
)

func TestParseIsExact(t *testing.T) {
	cases := map[string]Cents{"12.34": 1234, "12.3": 1230, "12": 1200, "0.07": 7, ".5": 50, "473.63": 47363, "1.230": 123}
	for in, want := range cases {
		if got, err := Parse(in); err != nil || got != want {
			t.Errorf("Parse(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"-1", "1.234", "abc", "1.2.3"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("Parse(%q) should fail", bad)
		}
	}
}

func TestFromFloat(t *testing.T) {
	if c, _ := FromFloat(0.1 + 0.2); c != 30 {
		t.Fatal(c)
	}
	if c, _ := FromFloat(19.995); c != 2000 && c != 1999 {
		t.Fatal(c)
	}
	for _, bad := range []float64{-0.01, math.NaN(), math.Inf(1), 1e9} {
		if _, err := FromFloat(bad); err == nil {
			t.Errorf("FromFloat(%v) should fail", bad)
		}
	}
	if Cents(47363).String() != "473.63" || Cents(5).String() != "0.05" {
		t.Fatal("String")
	}
}
