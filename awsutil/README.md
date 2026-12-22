# Package [cloudeng.io/aws/awsutil](https://pkg.go.dev/cloudeng.io/aws/awsutil?tab=doc)

```go
import cloudeng.io/aws/awsutil
```


## Functions
### Func AccountID
```go
func AccountID(ctx context.Context, cfg aws.Config) (string, error)
```
AccountID returns the account id from the aws.Config and caches it locally.

### Func InterpretError
```go
func InterpretError(err error) error
```
InterpretError attempts to interpret AWS SDK errors and either improve the
error reporting to the caller and/or map to already defined error types as
fs.ErrNotExist.

secretmanager.ResourceNotFoundException is mapped to fs.ErrNotExist, and
secretmanager.InvalidRequestException with "currently marked deleted" in the
message is also mapped to fs.ErrNotExist, as the secret is not accessible.

The error message "security token included in the request is invalid" can
be caused by multiple issues, such as an incorrect Secret Access Key,
an expired Session Token (very common with IAM roles/temporary credentials),
or an incorrect Access Key ID. This is interpreted and the returned error is
wrapped with a hint to check AWS credentials/configuration.

### Func IsARN
```go
func IsARN(name string) bool
```
IsArn returns true if the supplied string is an ARN.

### Func IsAccessDenied
```go
func IsAccessDenied(err error) bool
```
IsAccessDenied returns true if err is, or wraps, an AWS API error whose code
indicates that access was denied. Services differ in the code that they use:
S3 uses "AccessDenied", whereas most others, eg. Secrets Manager, Systems
Manager and KMS, use "AccessDeniedException".

### Func Region
```go
func Region(_ context.Context, cfg aws.Config) string
```
Region obtains the AWS region either from the supplied config or from the
environment.

### Func WrapFSError
```go
func WrapFSError(sentinel, err error) error
```
WrapFSError returns an error that wraps both sentinel, eg. fs.ErrNotExist
or fs.ErrPermission, and err, so that errors.Is(sentinel) succeeds while the
original error remains available via errors.Is and errors.As.




