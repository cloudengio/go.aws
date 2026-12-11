// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package storelock_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"cloudeng.io/algo/ratecontrol"
	"cloudeng.io/aws/internal/storelock"
	"cloudeng.io/file/objstore"
)

func TestLocalOnly(t *testing.T) {
	l := storelock.New(nil)
	if l.Distributed() {
		t.Error("unexpectedly distributed")
	}
	var err error
	release, lerr := l.Lock(t.Context(), "k")
	if lerr != nil {
		t.Fatal(lerr)
	}
	release(&err)
	if err != nil {
		t.Error(err)
	}
}

type recordingLocker struct {
	objstore.Locker
	mu      sync.Mutex
	held    int
	maxHeld int
	ctxDone bool // unlock was called with a done context.
	unlockE error
}

func (r *recordingLocker) Lock(ctx context.Context, key string) (func(context.Context) error, error) {
	unlock, err := r.Locker.Lock(ctx, key)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.held++
	r.maxHeld = max(r.maxHeld, r.held)
	r.mu.Unlock()
	return func(ctx context.Context) error {
		r.mu.Lock()
		r.held--
		r.ctxDone = ctx.Err() != nil
		r.mu.Unlock()
		if err := unlock(ctx); err != nil {
			return err
		}
		return r.unlockE
	}, nil
}

func newRecorder() *recordingLocker {
	return &recordingLocker{Locker: objstore.NewLeaseLocker(objstore.NewMemory(), "l/", time.Minute,
		objstore.WithLeaseBackoff(fastLeasePoll))}
}

func TestDistributedExcludes(t *testing.T) {
	rec := newRecorder()
	l := storelock.New(rec)
	if !l.Distributed() {
		t.Fatal("not distributed")
	}
	var wg sync.WaitGroup
	counter := 0
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var err error
			release, lerr := l.Lock(t.Context(), "k")
			if lerr != nil {
				t.Error(lerr)
				return
			}
			counter++
			release(&err)
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if counter != 20 || rec.maxHeld != 1 {
		t.Errorf("counter %v, max distributed holders %v", counter, rec.maxHeld)
	}
}

func TestUnlockErrorAndContext(t *testing.T) {
	rec := newRecorder()
	boom := errors.New("lost")
	rec.unlockE = boom
	l := storelock.New(rec)

	// A cancelled context must not prevent the distributed unlock.
	ctx, cancel := context.WithCancel(t.Context())
	release, err := l.Lock(ctx, "k")
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	var opErr error
	release(&opErr)
	if !errors.Is(opErr, boom) {
		t.Errorf("got %v, want %v", opErr, boom)
	}
	if rec.ctxDone {
		t.Error("unlock was given a done context")
	}

	// An existing error is not replaced.
	release, err = l.Lock(t.Context(), "k")
	if err != nil {
		t.Fatal(err)
	}
	first := errors.New("first")
	opErr = first
	release(&opErr)
	if !errors.Is(opErr, first) {
		t.Errorf("got %v, want %v", opErr, first)
	}
}

func TestLockContext(t *testing.T) {
	l := storelock.New(newRecorder())
	release, err := l.Lock(t.Context(), "k")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if _, err := l.Lock(ctx, "k"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v, want DeadlineExceeded", err)
	}
	var e error
	release(&e)
}

// fastLeasePoll polls far more often than DefaultLeaseBackoff, so that a test
// waiting on a lease does not wait 50ms at a time.
func fastLeasePoll() ratecontrol.Backoff {
	return ratecontrol.NewExponentialBackoff(2*time.Millisecond, 1,
		ratecontrol.WithRandomizedDelays(true), ratecontrol.WithUnlimitedRetries(true))
}
