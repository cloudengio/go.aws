# Package [cloudeng.io/aws/awssecretsfs](https://pkg.go.dev/cloudeng.io/aws/awssecretsfs?tab=doc)

```go
import cloudeng.io/aws/awssecretsfs
```

Package awssecrets provides an implementation of fs.ReadFileFS that reads
secrets from the AWS secretsmanager.

## Variables
### ErrSecretTooLarge
```go
ErrSecretTooLarge = errors.New("secret exceeds the 65536 byte Secrets Manager limit")

```
ErrSecretTooLarge is returned by Store.Put when the data, with the store's
one byte encoding header, exceeds the Secrets Manager limit.



## Types
### Type Client
```go
type Client interface {
	ListSecretVersionIds(ctx context.Context, params *secretsmanager.ListSecretVersionIdsInput, optFns ...func(*secretsmanager.Options)) (*secretsmanager.ListSecretVersionIdsOutput, error)
	ListSecrets(ctx context.Context, params *secretsmanager.ListSecretsInput, optFns ...func(*secretsmanager.Options)) (*secretsmanager.ListSecretsOutput, error)
	GetSecretValue(ctx context.Context, params *secretsmanager.GetSecretValueInput, optFns ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error)
	DeleteSecret(ctx context.Context, params *secretsmanager.DeleteSecretInput, optFns ...func(*secretsmanager.Options)) (*secretsmanager.DeleteSecretOutput, error)
	PutSecretValue(ctx context.Context, params *secretsmanager.PutSecretValueInput, optFns ...func(*secretsmanager.Options)) (*secretsmanager.PutSecretValueOutput, error)
	CreateSecret(ctx context.Context, params *secretsmanager.CreateSecretInput, optFns ...func(*secretsmanager.Options)) (*secretsmanager.CreateSecretOutput, error)
	DescribeSecret(ctx context.Context, params *secretsmanager.DescribeSecretInput, optFns ...func(*secretsmanager.Options)) (*secretsmanager.DescribeSecretOutput, error)
	RestoreSecret(ctx context.Context, params *secretsmanager.RestoreSecretInput, optFns ...func(*secretsmanager.Options)) (*secretsmanager.RestoreSecretOutput, error)
}
```
Client represents the set of AWS Secrets service methods used by
awssecretsfs.


### Type Option
```go
type Option func(o *options)
```
Option represents an option to New.

### Functions

```go
func WithAllowCreation(allow bool) Option
```
WithAllowCreation specifies whether creation of new secrets is allowed.


```go
func WithAllowUpdates(allow bool) Option
```
WithAllowUpdates specifies whether writes to existing secrets are allowed.


```go
func WithRecoveryDelay(days int64) Option
```
WithRecoveryDelay specifies the number of days to retain a secret after
deletion. Set to 0 for immediate deletion without recovery. The default is 7
days for the filesystem and 0 for Store.


```go
func WithSecretsClient(client Client) Option
```
WithSecretsClient specifies the secretsmanager.Client to use. If not
specified, a new is created.


```go
func WithSecretsOptions(opts ...func(*secretsmanager.Options)) Option
```
WithSecretsOptions wraps secretsmanager.Options for use when creating an
s3.Client.


```go
func WithSingleFlight(enabled bool) Option
```
WithSingleFlight specifies whether to use singleflight to suppress duplicate
Read calls to secretsmanager for the same secret.


```go
func WithStoreLocker(l objstore.Locker) Option
```
WithStoreLocker specifies a distributed lock manager for Store, which then
holds a lock on each secret for the duration of every Put, Delete and Take,
and reports objstore.ScopeGlobal. All clients of the secrets must use the
same Locker, which is not used by the filesystem.




### Type Store
```go
type Store struct {
	// contains filtered or unexported fields
}
```
Store is an objstore.Store and objstore.Lister backed by AWS Secrets
Manager. Because Secrets Manager does not support native compare-and-swap
across independent operations, Store serializes operations per key using
in-process locks and derives versions from object contents. It reports
objstore.ScopeProcess unless WithStoreLocker is used, in which case it also
takes a distributed lock for each mutation and reports objstore.ScopeGlobal,
provided that every client of the secrets uses a Store with the same
locking. Keys, and the prefix, may only contain the characters that Secrets
Manager allows in names (letters, digits and "/_+=.@-"), and values are
limited to 65535 bytes.

### Functions

```go
func NewStore(cfg aws.Config, prefix string, opts ...Option) *Store
```
NewStore creates a new Store backed by AWS Secrets Manager. If prefix is
non-empty, keys are stored under "<prefix>/<key>". By default, Store sets
the deletion recovery window to 0 (immediate deletion without recovery) so
Delete and Take take effect immediately; use WithRecoveryDelay to override,
in which case a Put to a key that is awaiting deletion restores it first.
cfg is not used if WithSecretsClient is specified.



### Methods

```go
func (s *Store) Delete(ctx context.Context, key string, ifMatch objstore.Version) (err error)
```
Delete implements objstore.Store.


```go
func (s *Store) Get(ctx context.Context, key string) ([]byte, objstore.Version, error)
```
Get implements objstore.Store.


```go
func (s *Store) List(ctx context.Context, prefix string) iter.Seq2[string, error]
```
List implements objstore.Lister.


```go
func (s *Store) Put(ctx context.Context, key string, data []byte, opts objstore.PutOptions) (ver objstore.Version, err error)
```
Put implements objstore.Store.


```go
func (s *Store) Scope() objstore.Scope
```
Scope implements objstore.Store.


```go
func (s *Store) Take(ctx context.Context, key string) (data []byte, err error)
```
Take implements objstore.Store.




### Type T
```go
type T struct {
	// contains filtered or unexported fields
}
```
T implements fs.ReadFileFS for secretsmanager.

### Functions

```go
func New(cfg aws.Config, options ...Option) *T
```
New creates a new instance of fs.ReadFile backed by the secretsmanager.


```go
func NewSecretsFS(cfg aws.Config, options ...Option) *T
```
NewSecretsFS creates a new instance of T.



### Methods

```go
func (smfs *T) Delete(ctx context.Context, nameOrArn string) error
```
Delete deletes the secret with the given name. Name can be the short name of
the secret or the ARN.


```go
func (smfs *T) Open(name string) (fs.File, error)
```
Open implements fs.FS. Name can be the short name of the secret or the ARN.


```go
func (smfs *T) ReadFile(name string) ([]byte, error)
```
ReadFile implements fs.ReadFileFS. Name can be the short name of the secret
or the ARN.


```go
func (smfs *T) ReadFileCtx(ctx context.Context, nameOrArn string) ([]byte, error)
```
ReadFileCtx is like ReadFile but with a context.


```go
func (smfs *T) WriteFile(nameOrArn string, data []byte, mode fs.FileMode) error
```


```go
func (smfs *T) WriteFileCtx(ctx context.Context, nameOrArn string, data []byte, _ fs.FileMode) error
```







