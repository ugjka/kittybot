package kitty

import (
	"testing"
	"time"
)

func TestRateLimiterStartsFull(t *testing.T) {
	rl := newRateLimiter(5, 10*time.Second)
	for i := 0; i < 5; i++ {
		if rl.drop() {
			t.Fatalf("reply %d dropped, a new bucket should allow a burst of 5", i+1)
		}
	}
	if !rl.drop() {
		t.Fatal("reply 6 went through, the burst should be capped at 5")
	}
}

func TestRateLimiterRefills(t *testing.T) {
	rl := newRateLimiter(2, 100*time.Millisecond)
	rl.start()
	defer rl.kill()
	rl.drop()
	rl.drop()
	if !rl.drop() {
		t.Fatal("bucket should be empty after the burst")
	}
	time.Sleep(150 * time.Millisecond) // > one token interval of 50ms
	if rl.drop() {
		t.Fatal("no token was added back after one interval")
	}
}
