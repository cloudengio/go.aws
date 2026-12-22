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
parameter names start with a "/", so the URI form has three slashes.

The FS is intended for reading configuration files, for example via
cloudeng.io/cmdutil/cmdconfig with Spec.FS set to an instance of T and
Spec.Dirs set to an "ssm://" prefix. Directories are not supported: Stat
reports every parameter as a regular file and a name that is not a parameter
as not existing.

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
"ssm://" prefix removed.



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
func WithClient(client Client) Option
```
WithClient specifies the client to use. If not specified, one is created
from the aws.Config passed to New.


```go
func WithDecryption(decrypt bool) Option
```
WithDecryption controls whether SecureString parameters are decrypted,
the default is true. Decryption requires kms:Decrypt on the key used to
encrypt the parameter.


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







