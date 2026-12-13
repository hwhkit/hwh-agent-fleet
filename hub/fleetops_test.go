package hub

import (
	"testing"
	"time"
)

func TestRateLimiter(t *testing.T) {
	l := newRateLimiter(3, 50*time.Millisecond)
	for i := 0; i < 3; i++ {
		if ok, _ := l.allow("1.2.3.4"); !ok {
			t.Fatalf("attempt %d refused", i+1)
		}
	}
	if ok, wait := l.allow("1.2.3.4"); ok || wait <= 0 {
		t.Fatalf("4th attempt: ok=%v wait=%v", ok, wait)
	}
	if ok, _ := l.allow("5.6.7.8"); !ok {
		t.Fatal("limits must be per key")
	}
	time.Sleep(60 * time.Millisecond)
	if ok, _ := l.allow("1.2.3.4"); !ok {
		t.Fatal("window must reset")
	}
}

func TestTicketsAreSingleUse(t *testing.T) {
	var tk tickets
	r := tk.issue("operator:admin")
	if a, ok := tk.redeem(r.Ticket); !ok || a != "operator:admin" {
		t.Fatalf("redeem: %q %v", a, ok)
	}
	if _, ok := tk.redeem(r.Ticket); ok {
		t.Fatal("second redeem must fail")
	}
	if _, ok := tk.redeem("nope"); ok {
		t.Fatal("unknown ticket accepted")
	}
}
