package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes/fake"
)

// Two replicas share a lease: only one works, and the other takes over once it stops.
func TestOnlyTheLeaderWorks(t *testing.T) {
	cs := fake.NewClientset()
	var working atomic.Int32
	start := func(name string) (context.CancelFunc, chan error, *atomic.Bool) {
		t.Setenv("POD_NAME", name) // Read synchronously at the start of lead.
		ctx, cancel := context.WithCancel(context.Background())
		var led atomic.Bool
		out := make(chan error, 1)
		go func() {
			out <- lead(ctx, cs, func(ctx context.Context) error {
				if working.Add(1) > 1 {
					t.Error("two leaders at once")
				}
				led.Store(true)
				<-ctx.Done()
				working.Add(-1)
				return ctx.Err()
			})
		}()
		time.Sleep(200 * time.Millisecond)
		return cancel, out, &led
	}
	stopA, doneA, ledA := start("a")
	waitFor(t, "a to lead", ledA.Load)
	stopB, doneB, ledB := start("b")
	time.Sleep(3 * retryPeriod)
	if ledB.Load() {
		t.Fatal("b worked while a led")
	}
	stopA() // A shuts down cleanly and releases the lease.
	if err := <-doneA; err != context.Canceled {
		t.Fatalf("a: %v", err)
	}
	waitFor(t, "b to take over", ledB.Load)
	stopB()
	<-doneB
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * leaseDuration)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
