// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

// Package storelock provides the locking used by the object stores to make
// read-modify-write sequences atomic: in-process always, and across
// processes when an objstore.Locker is supplied.
package storelock

import (
	"context"
	"time"

	"cloudeng.io/file/objstore"
	"cloudeng.io/sync/ctxsync"
)

// unlockTimeout bounds the release of a distributed lock, which is attempted
// even if the operation's context is done.
const unlockTimeout = 10 * time.Second

// T acquires an in-process lock and then, if configured, a distributed lock.
type T struct {
	local *ctxsync.KeyedMutex
	dist  objstore.Locker
}

// New returns a T that uses dist, if not nil, in addition to in-process locks.
func New(dist objstore.Locker) *T {
	return &T{local: ctxsync.NewKeyedMutex(ctxsync.DefaultStripes), dist: dist}
}

// Distributed reports whether a distributed lock is in use.
func (t *T) Distributed() bool {
	return t.dist != nil
}

// Lock acquires the locks for key. The returned release function must be
// called exactly once, usually via defer with a pointer to the caller's
// named error result: it releases the locks and, if *err is nil, stores in
// it any failure to release the distributed lock, which means that mutual
// exclusion may not have been preserved.
func (t *T) Lock(ctx context.Context, key string) (release func(err *error), err error) {
	unlockLocal, err := t.local.Lock(ctx, key)
	if err != nil {
		return nil, err
	}
	if t.dist == nil {
		return func(*error) { unlockLocal() }, nil
	}
	unlockDist, err := t.dist.Lock(ctx, key)
	if err != nil {
		unlockLocal()
		return nil, err
	}
	return func(errp *error) {
		defer unlockLocal()
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unlockTimeout)
		defer cancel()
		if uerr := unlockDist(uctx); uerr != nil && *errp == nil {
			*errp = uerr
		}
	}, nil
}
