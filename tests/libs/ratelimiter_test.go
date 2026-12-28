package libs_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alonecandies/golwarc/libs"
)

// allowed counts how many requests pass without waiting. It stops at max so that
// a limiter that never refuses fails the test instead of hanging it.
func allowed(rl *libs.RateLimiter, max int) int {
	n := 0
	for n < max && rl.Allow() {
		n++
	}
	return n
}

func TestRateLimiter_BurstAndDefaults(t *testing.T) {
	tests := []struct {
		name string
		cfg  libs.RateLimiterConfig
		want int
	}{
		{"explicit burst", libs.RateLimiterConfig{RequestsPerSecond: 1, Burst: 3}, 3},
		{"burst defaults to rate", libs.RateLimiterConfig{RequestsPerSecond: 2}, 2},
		{"both default", libs.RateLimiterConfig{}, 10},
		{"negative values", libs.RateLimiterConfig{RequestsPerSecond: -5, Burst: -5}, 10},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// A token may refill while counting on a loaded machine.
			got := allowed(libs.NewRateLimiter(tt.cfg), 100)
			if got < tt.want || got > tt.want+1 {
				t.Errorf("allowed %d requests at once, want %d", got, tt.want)
			}
		})
	}
}

func TestRateLimiter_Wait(t *testing.T) {
	rl := libs.NewRateLimiter(libs.RateLimiterConfig{RequestsPerSecond: 20, Burst: 1})
	start := time.Now()
	for i := 0; i < 3; i++ {
		if err := rl.Wait(context.Background()); err != nil {
			t.Fatalf("Wait() error = %v", err)
		}
	}
	// Two of the three have to wait 50ms each.
	if elapsed := time.Since(start); elapsed < 90*time.Millisecond {
		t.Errorf("3 requests at 20/s took %v, the limit is not enforced", elapsed)
	}
}

func TestRateLimiter_GivesUp(t *testing.T) {
	// One token per second: after the first, the next is far beyond the deadlines.
	rl := libs.NewRateLimiter(libs.RateLimiterConfig{RequestsPerSecond: 1, Burst: 1})
	rl.Allow()

	if err := rl.WaitWithTimeout(10 * time.Millisecond); err == nil {
		t.Error("WaitWithTimeout() should fail when no token arrives in time")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := rl.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Wait(canceled) error = %v, want context.Canceled", err)
	}
	if err := rl.WaitN(context.Background(), 2); err == nil {
		t.Error("WaitN() above the burst can never succeed and must fail")
	}
	if delay := rl.Reserve().Delay(); delay <= 0 {
		t.Errorf("Reserve() delay = %v, want a wait", delay)
	}
}

func TestRateLimiter_Reconfigure(t *testing.T) {
	rl := libs.NewRateLimiter(libs.RateLimiterConfig{RequestsPerSecond: 1, Burst: 1})
	rl.Allow()
	rl.SetLimit(1000)
	if err := rl.WaitWithTimeout(500 * time.Millisecond); err != nil {
		t.Errorf("SetLimit() had no effect: %v", err)
	}
	rl.SetBurst(5)
	if err := rl.WaitN(context.Background(), 5); err != nil {
		t.Errorf("SetBurst() had no effect: %v", err)
	}
}
