# Package [cloudeng.io/aws/ssmparamfs](https://pkg.go.dev/cloudeng.io/aws/ssmparamfs?tab=doc)

```go
import cloudeng.io/aws/ssmparamfs
```

Package ssmparamfs provides a read-only implementation of file.FS and
file.ReadFileFS backed by the AWS Systems Manager Parameter Store. Each
parameter is treated as a file whose contents are the parameter's value.

Names may be given either as parameter names, eg. "/app/config.yml",
or as URIs with the "ssm" scheme, eg. "ssm:///app/config.yml", in which case
the "ssm://" prefix is removed to obtain the parameter name. Hierarchical
parameter names start with a "/", so the URI form has three slashes. The
Parameter Store rejects names that contain a "/" but do not start with one,
so such names, eg. "ssm://app/config.yml", are treated as if they started
with a "/", ie. as "/app/config.yml".

Any name accepted by GetParameter may be used, including a version or label
selector, eg. "/app/config.yml:3" or "/app/config.yml:prod", and the ARN of
a parameter shared from another account. A selector that does not exist is
reported as fs.ErrNotExist.

The FS is intended for reading configuration files, for example via
cloudeng.io/cmdutil/cmdconfig with Spec.FS set to an instance of T and
Spec.Dirs set to an "ssm://" prefix. Directories are not supported: Stat
reports every parameter as a regular file and a name that is not a parameter
as not existing.

Every Stat, Open and ReadFile is a GetParameter call, with decryption
unless disabled by WithDecryption, so Stat requires the same permissions as
ReadFile. cmdconfig calls Stat on every candidate name when searching for a
file and then reads the one it finds, which can amount to several calls per
file, each counting against the GetParameter quota and, for a SecureString,
a KMS decrypt. Concurrent requests for the same name are always combined
into a single call, and WithCache can be used to reuse the value fetched by
Stat for the read that follows it.

## Constants
### Scheme
```go
const Scheme = "ssm"
```
Scheme is the URI scheme used for Parameter Store names.



## Functions
### Func ParameterName
```go
func ParameterName(name string) string
```
ParameterName returns the Parameter Store name for name, ie. name with any
"ssm://" prefix removed. A name, other than an ARN, that contains a "/" but
does not start with one is invalid in the Parameter Store and is returned
with a leading "/", eg. "ssm://app/config.yml" yields "/app/config.yml".



## Types
### Type Client
```go
type Client interface {
	GetParameter(ctx context.Context, params *ssm.GetParameterInput, optFns ...func(*ssm.Options)) (*ssm.GetParameterOutput, error)
}
```
Client represents the set of Parameter Store methods used by ssmparamfs.


### Type Option
```go
type Option func(o *options)
```
Option represents an option to New.

### Functions

```go
func WithCache(ttl time.Duration) Option
```
WithCache enables caching of the parameters that are fetched, so that a Stat
followed by a ReadFile or Open of the same name, as performed by cmdconfig,
results in a single GetParameter call. Cached values are reused for ttl,
so a change to a parameter may not be seen for up to ttl; a ttl of zero, the
default, disables caching. Only parameters that were found are cached and,
if decryption is enabled, the cache holds decrypted values in memory.


```go
func WithClient(client Client) Option
```
WithClient specifies the client to use. If not specified, one is created
from the aws.Config passed to New.


```go
func WithDecryption(decrypt bool) Option
```
WithDecryption controls whether SecureString parameters are decrypted,
the default is true. Decryption requires kms:Decrypt on the key used to
encrypt the parameter, and since Stat fetches the parameter it applies to
Stat as well as to Open and ReadFile.


```go
func WithSSMOptions(opts ...func(*ssm.Options)) Option
```
WithSSMOptions wraps ssm.Options for use when creating an ssm.Client.




### Type T
```go
type T struct {
	// contains filtered or unexported fields
}
```
T implements file.FS and file.ReadFileFS for the Parameter Store.

### Functions

```go
func New(cfg aws.Config, opts ...Option) *T
```
New creates a new instance of T.



### Methods

```go
func (pfs *T) Base(name string) string
```
Base implements file.FS.


```go
func (pfs *T) IsNotExist(err error) bool
```
IsNotExist implements file.FS.


```go
func (pfs *T) IsPermissionError(err error) bool
```
IsPermissionError implements file.FS.


```go
func (pfs *T) Join(components ...string) string
```
Join implements file.FS. It joins the components with "/", preserving any
"ssm://" prefix on the first component.


```go
func (pfs *T) Lstat(ctx context.Context, name string) (file.Info, error)
```
Lstat implements file.FS, it is the same as Stat.


```go
func (pfs *T) Open(name string) (fs.File, error)
```
Open implements fs.FS.


```go
func (pfs *T) OpenCtx(ctx context.Context, name string) (fs.File, error)
```
OpenCtx implements file.FS.


```go
func (pfs *T) ReadFile(name string) ([]byte, error)
```
ReadFile implements file.ReadFileFS.


```go
func (pfs *T) ReadFileCtx(ctx context.Context, name string) ([]byte, error)
```
ReadFileCtx implements file.ReadFileFS.


```go
func (pfs *T) Readlink(_ context.Context, name string) (string, error)
```
Readlink implements file.FS, the Parameter Store has no symbolic links.


```go
func (pfs *T) Scheme() string
```
Scheme implements file.FS.


```go
func (pfs *T) Stat(ctx context.Context, name string) (file.Info, error)
```
Stat implements file.FS. It fetches the parameter, so that its size is
known, and reports it as a read-only regular file whose modification time is
that of the parameter's last update.


```go
func (pfs *T) SysXAttr(existing any, _ file.XAttr) any
```
SysXAttr implements file.FS.


```go
func (pfs *T) XAttr(_ context.Context, _ string, _ file.Info) (file.XAttr, error)
```
XAttr implements file.FS, parameters have no extended attributes.







