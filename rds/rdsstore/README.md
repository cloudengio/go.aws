# Package [cloudeng.io/aws/rds/rdsstore](https://pkg.go.dev/cloudeng.io/aws/rds/rdsstore?tab=doc)

```go
import cloudeng.io/aws/rds/rdsstore
```

Package rdsstore opens a cloudeng.io/file/objstore/sqlstore.Store on an
Amazon RDS or Aurora database, supplying the parts that are specific to AWS:
IAM database authentication, the TLS that it requires, and the connection
pooling and token rotation that short lived tokens need.

The store itself, including its table and the SQL it issues, is sqlstore's;
everything here is about reaching the database. See NewMySQL for RDS and
Aurora MySQL, NewPostgres for RDS and Aurora PostgreSQL, and NewFromPool for
Aurora DSQL or any database already reached through a pgx pool.

IAM authentication avoids a stored password: a token is generated locally
from the caller's AWS credentials, is valid for fifteen minutes and is
needed only to open a connection, not to keep one open. A fresh token is
therefore generated for each new connection rather than on a timer.

## Constants
### DefaultTokenExpiration
```go
const DefaultTokenExpiration = 15 * time.Minute
```
DefaultTokenExpiration is how long an RDS IAM authentication token is valid
for, which AWS fixes at fifteen minutes.



## Functions
### Func TokenGenerator
```go
func TokenGenerator(p Params) dbpool.TokenGenerator
```
TokenGenerator returns a dbpool.TokenGenerator that builds an RDS IAM
authentication token for p, so that a caller assembling its own pool,
or using one for more than this store, authenticates it the same way.
It is the RDS counterpart of dsql.TokenGenerator.



## Types
### Type Option
```go
type Option func(*options)
```
Option represents an option to NewMySQL, NewPostgres and NewFromPool.

### Functions

```go
func WithConnectionLimits(maxOpen, maxIdle int) Option
```
WithConnectionLimits sets the limits applied to the underlying *sql.DB,
see sql.DB.SetMaxOpenConns and sql.DB.SetMaxIdleConns. Values that are not
positive leave the database/sql defaults in place.


```go
func WithPassword(password string) Option
```
WithPassword authenticates with a password instead of an IAM token, for a
database that does not have IAM authentication enabled. The password is used
as given; no token is generated and the AWS credentials are unused.


```go
func WithRootCAs(pem []byte) Option
```
WithRootCAs verifies the database against pem, an RDS certificate bundle
in PEM form, which is the usual way to meet what WithTLSConfig describes.
A bundle that holds no certificate is reported by the function that opens
the store, an Option having no way to fail.


```go
func WithSchema(schema sqlstore.Schema) Option
```
WithSchema sets the table the store uses, see sqlstore.Schema for what is
required of it. The default is sqlstore.DefaultSchema. An invalid schema
is reported by the function that opens the store, and a table created other
than by the store's CreateTableDDL can be verified with its Check.


```go
func WithStoreOptions(opts ...sqlstore.Option) Option
```
WithStoreOptions passes options through to sqlstore.New.


```go
func WithTLSConfig(c *tls.Config) Option
```
WithTLSConfig sets the TLS configuration used to reach the database.

One is almost always needed: RDS and Aurora certificates are issued by
Amazon's own certificate authorities, which are not in the host's trust
store, so the default configuration verifies against roots that will not
contain the database's issuer. Supply a configuration whose RootCAs hold the
regional or global RDS bundle, which AWS publishes and rotates and which is
therefore the caller's to keep current rather than this package's to embed.
See WithRootCAs for the common case.

ServerName is set to the endpoint's host if it is empty.




### Type Params
```go
type Params struct {
	// Endpoint is the database endpoint, as "host:port", eg. the cluster or
	// instance endpoint of an Aurora cluster. The port is required: it is
	// part of what an IAM token is signed over.
	Endpoint string
	// User is the database user, which must have been granted
	// rds_iam (PostgreSQL) or AWSAuthenticationPlugin (MySQL) for IAM
	// authentication to succeed.
	User string
	// Database is the database, or schema in MySQL terms, that holds the
	// store's table.
	Database string
	// Region is the region the database is in. It defaults to the region of
	// the aws.Config it is used with.
	Region string
}
```
Params identifies the database to connect to and the user to connect as.


### Type Store
```go
type Store struct {
	*sqlstore.Store
	// contains filtered or unexported fields
}
```
Store is an objstore.Store on an RDS or Aurora database. It owns the *sql.DB
it was built with and must be closed when it is no longer needed.

### Functions

```go
func NewFromPool(pool *dbpool.Pool, opts ...Option) (*Store, error)
```
NewFromPool returns a Store on the database reached by pool, which the
returned Store does not own: closing it closes the *sql.DB wrapped around
the pool, and the caller remains responsible for the pool itself.

It is how an Aurora DSQL cluster is used, since DSQL's tokens and endpoint
are built by cloudeng.io/aws/rds/dsql rather than by RDS IAM:

    pool, err := dbpool.NewConnectionPool(ctx, poolConfig,
    	dbpool.WithServerName(endpoint),
    	dbpool.WithTokenGenerator(dsql.TokenGenerator(endpoint, true), time.Hour))
    store, err := rdsstore.NewFromPool(pool)

The Postgres dialect is used, DSQL being PostgreSQL compatible. The store
issues no transactions and does not depend on SELECT ... FOR UPDATE, both of
which DSQL restricts.


```go
func NewMySQL(ctx context.Context, cfg aws.Config, p Params, opts ...Option) (*Store, error)
```
NewMySQL returns a Store on an RDS or Aurora MySQL database. Each new
connection is authenticated with a freshly generated IAM token unless
WithPassword is used.

The table is not created: create it with the migrations that manage the
enclosing schema, which may apply the store's CreateTableDDL, or call
CreateTable for a table the caller owns outright. The store's Check verifies
a table created some other way.


```go
func NewPostgres(ctx context.Context, cfg aws.Config, p Params, opts ...Option) (*Store, error)
```
NewPostgres returns a Store on an RDS or Aurora PostgreSQL database, reached
through a pgx pool that generates a fresh IAM token for each connection,
as NewMySQL does.

The pool's connections are retired before their tokens expire, since pgx
reconnects on its own and a reconnection needs a token that is still valid.



### Methods

```go
func (s *Store) Close() error
```
Close closes the underlying database, releasing its connections. Operations
on the store after it fail. A pool passed to NewFromPool is left open,
being the caller's.


```go
func (s *Store) DB() *sql.DB
```
DB returns the database the store uses, for a caller that wants to apply
the store's CreateTableDDL with its own migrations, or to inspect the pool's
statistics.







