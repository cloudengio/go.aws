# Package [cloudeng.io/aws/cmdutil](https://pkg.go.dev/cloudeng.io/aws/cmdutil?tab=doc)

```go
import cloudeng.io/aws/cmdutil
```

Package cmdutil provides helpers for command-line tools that use AWS,
including a keychain factory and pre-hook helpers for creating and
storing read-only and read/write AWS Secrets Manager backed keychain
filesystems in a context. The keychain filesystems are stored using
cloudeng.io/cmdutil/keys/keyscmd so that they are accessible to commands
that are agnostic of the keychain backend.

## Constants
### KeychainName
```go
const KeychainName = "aws-secrets"
```
KeychainName is the name under which KeychainFactory is conventionally
registered in a keyscmd.KeychainRegistry.



## Functions
### Func KeychainFactory
```go
func KeychainFactory(ctx context.Context, args ...any) (file.ReadWriteFileFS, error)
```
KeychainFactory is a keyscmd.KeychainFactory that creates an AWS Secrets
Manager backed keychain. args may contain an awsconfig.AWSConfig (the first
one is used, the zero value otherwise) and any number of awssecretsfs.Option
values. AWS is always enabled for the loaded configuration.

### Func KeychainPreHook
```go
func KeychainPreHook(id string, cfg awsconfig.AWSConfig, opts ...awssecretsfs.Option) subcmd.PreHook
```
KeychainPreHook returns a subcmd.PreHook that calls WithKeychainFS with cfg.

### Func NewKeychainFS
```go
func NewKeychainFS(ctx context.Context, cfg awsconfig.AWSConfig, opts ...awssecretsfs.Option) (ro, rw *awssecretsfs.T, err error)
```
NewKeychainFS loads the AWS configuration specified by cfg once and returns
read-only and read/write AWS Secrets Manager filesystems that share it.
The read/write filesystem allows secrets to be created and updated;
additional options are applied to both filesystems.

### Func WithKeychainFS
```go
func WithKeychainFS(ctx context.Context, cfg awsconfig.AWSConfig, opts ...awssecretsfs.Option) (context.Context, error)
```
WithKeychainFS creates both a read-only and a read/write AWS
Secrets Manager keychain filesystem from cfg and stores them in
ctx, accessible via keyscmd.ReadOnlyKeychainFSFromContext and
keyscmd.ReadWriteKeychainFSFromContext.




