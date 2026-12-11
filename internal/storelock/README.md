# Package [cloudeng.io/aws/internal/storelock](https://pkg.go.dev/cloudeng.io/aws/internal/storelock?tab=doc)

```go
import cloudeng.io/aws/internal/storelock
```

Package storelock provides the locking used by the object stores to make
read-modify-write sequences atomic: in-process always, and across processes
when an objstore.Locker is supplied.

## Types
### Type T
```go
type T struct {
	// contains filtered or unexported fields
}
```
T acquires an in-process lock and then, if configured, a distributed lock.

### Functions

```go
func New(dist objstore.Locker) *T
```
New returns a T that uses dist, if not nil, in addition to in-process locks.



### Methods

```go
func (t *T) Distributed() bool
```
Distributed reports whether a distributed lock is in use.


```go
func (t *T) Lock(ctx context.Context, key string) (release func(err *error), err error)
```
Lock acquires the locks for key. The returned release function must be
called exactly once, usually via defer with a pointer to the caller's named
error result: it releases the locks and, if *err is nil, stores in it any
failure to release the distributed lock, which means that mutual exclusion
may not have been preserved.







