package chaos

import "testing"

func TestHitEndpoints(t *testing.T) {
	for i := 0; i < 20; i++ {
		if Hit(0) {
			t.Fatal("zero hit")
		}
		if !Hit(1) {
			t.Fatal("one missed")
		}
	}
}

func TestIntInclusive(t *testing.T) {
	if Int(4, 4) != 4 {
		t.Fatal("single value")
	}
	for i := 0; i < 100; i++ {
		n := Int(2, 5)
		if n < 2 || n > 5 {
			t.Fatalf("out of range %d", n)
		}
	}
}
