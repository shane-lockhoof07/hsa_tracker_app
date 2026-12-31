package auth

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var ctx = context.Background()

func matches(hash, pw string) bool {
	ok, err := Verify(ctx, hash, pw)
	return ok && err == nil
}

func TestHashAndVerify(t *testing.T) {
	h, err := Hash(ctx, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !matches(h, "correct horse battery") || matches(h, "wrong") || matches("", "anything") {
		t.Fatal("verify")
	}
	h2, _ := Hash(ctx, "correct horse battery")
	if h == h2 {
		t.Fatal("salted hashes must differ")
	}
	if _, err := Hash(ctx, "short"); err == nil {
		t.Fatal("policy")
	}
	for _, bad := range []string{"$argon2id$v=19$m=32768,t=3,p=2$c2FsdHNhbHQ$", "$argon2id$v=19$m=999999999,t=3,p=2$c2FsdHNhbHQ$AAAAAAAAAAAAAAAAAAAAAA", "plain", "$bcrypt$x"} {
		if matches(bad, "x") {
			t.Errorf("malformed hash verified: %q", bad)
		}
	}
}

// A wrong username must cost what a wrong password costs: the written-out
// dummy is a real hash with the parameters new passwords get.
func TestDummyHashHasTheCurrentParameters(t *testing.T) {
	if ok, err := verify(ctx, dummyHash, dummyPassword); !ok || err != nil {
		t.Fatal("not a hash of dummyPassword", err)
	}
	h, _ := Hash(ctx, dummyPassword)
	params := func(h string) string { return strings.Join(strings.Split(h, "$")[:4], "$") }
	if params(h) != params(dummyHash) || len(h) != len(dummyHash) {
		t.Fatalf("the parameters changed: make dummyHash again\n%s\n%s", h, dummyHash)
	}
	if matches("", dummyPassword) {
		t.Fatal("the dummy password signs in")
	}
}

// Twenty sign-ins at once used to need 20 x 32 MB and got the API killed.
func TestSignInsAtOnceTakeTurns(t *testing.T) {
	h, _ := Hash(ctx, "correct horse battery")
	var peak atomic.Uint64
	done := make(chan struct{})
	go func() {
		for {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			peak.Store(max(peak.Load(), m.HeapInuse))
			select {
			case <-done:
				return
			case <-time.After(2 * time.Millisecond):
			}
		}
	}()
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !matches(h, "correct horse battery") || matches(h, fmt.Sprint("wrong", i)) {
				t.Error("a sign-in got the wrong answer")
			}
		}()
	}
	wg.Wait()
	close(done)
	if mb := peak.Load() >> 20; mb > 150 {
		t.Fatalf("peak heap %d MB", mb)
	}
}

func TestWaitingForATurnEnds(t *testing.T) {
	hashing <- struct{}{} // someone else's turn
	defer func(d time.Duration) { hashWait = d; <-hashing }(hashWait)
	hashWait = 10 * time.Millisecond
	if ok, err := Verify(ctx, "", "x"); ok || !errors.Is(err, ErrBusy) {
		t.Fatal("no end to the wait", ok, err)
	}
	hashWait = time.Hour
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := Hash(gone, "long enough password"); !errors.Is(err, ErrBusy) {
		t.Fatal("kept waiting for someone who left", err)
	}
}

func BenchmarkVerify(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		Verify(ctx, dummyHash, "wrong")
	}
}
