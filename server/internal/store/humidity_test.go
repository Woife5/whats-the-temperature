package store

import "testing"

func TestAbsoluteHumidity(t *testing.T) {
	if AbsoluteHumidity(20, nil) != nil {
		t.Fatal("nil humidity should give nil")
	}
	for _, c := range []struct{ t, rh, want float64 }{
		{20, 50, 8.64},
		{0, 100, 4.85},
		{30, 80, 24.28},
	} {
		if got := *AbsoluteHumidity(c.t, &c.rh); got != c.want {
			t.Errorf("AbsoluteHumidity(%v, %v) = %v, want %v", c.t, c.rh, got, c.want)
		}
	}
}
