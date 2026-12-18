// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

// Package rdsstore opens a cloudeng.io/file/objstore/sqlstore.Store on an
// Amazon RDS or Aurora database, supplying the parts that are specific to
// AWS: IAM database authentication, the TLS that it requires, and the
// connection pooling and token rotation that short lived tokens need.
//
// The store itself, including its table and the SQL it issues, is
// sqlstore's; everything here is about reaching the database. See
// NewMySQL for RDS and Aurora MySQL, NewPostgres for RDS and Aurora
// PostgreSQL, and NewFromPool for Aurora DSQL or any database already
// reached through a pgx pool.
//
// IAM authentication avoids a stored password: a token is generated locally
// from the caller's AWS credentials, is valid for fifteen minutes and is
// needed only to open a connection, not to keep one open. A fresh token is
// therefore generated for each new connection rather than on a timer.
package rdsstore

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net"
	"sync/atomic"
	"time"

	"cloudeng.io/aws/dbpool"
	"cloudeng.io/file/objstore/sqlstore"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/rds/auth"
	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/stdlib"
)

// DefaultTokenExpiration is how long an RDS IAM authentication token is
// valid for, which AWS fixes at fifteen minutes.
const DefaultTokenExpiration = 15 * time.Minute

// Params identifies the database to connect to and the user to connect as.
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

func (p Params) validate() error {
	switch {
	case p.Endpoint == "":
		return errors.New("rdsstore: no Endpoint")
	case p.User == "":
		return errors.New("rdsstore: no User")
	case p.Database == "":
		return errors.New("rdsstore: no Database")
	}
	if _, _, err := net.SplitHostPort(p.Endpoint); err != nil {
		return fmt.Errorf("rdsstore: Endpoint %q is not host:port: %w", p.Endpoint, err)
	}
	return nil
}

func (p Params) host() string {
	host, _, _ := net.SplitHostPort(p.Endpoint)
	return host
}

func (p Params) region(cfg aws.Config) string {
	if p.Region != "" {
		return p.Region
	}
	return cfg.Region
}

// Option represents an option to NewMySQL, NewPostgres and NewFromPool.
type Option func(*options)

type options struct {
	schema    *sqlstore.Schema
	store     []sqlstore.Option
	tlsConfig *tls.Config
	rootCAs   []byte
	password  string
	usePass   bool
	maxOpen   int
	maxIdle   int
}

// WithSchema sets the table the store uses, see sqlstore.Schema for what is
// required of it. The default is sqlstore.DefaultSchema. An invalid schema is
// reported by the function that opens the store, and a table created other
// than by the store's CreateTableDDL can be verified with its Check.
func WithSchema(schema sqlstore.Schema) Option {
	return func(o *options) { o.schema = &schema }
}

// WithStoreOptions passes options through to sqlstore.New.
func WithStoreOptions(opts ...sqlstore.Option) Option {
	return func(o *options) { o.store = append(o.store, opts...) }
}

// WithTLSConfig sets the TLS configuration used to reach the database.
//
// One is almost always needed: RDS and Aurora certificates are issued by
// Amazon's own certificate authorities, which are not in the host's trust
// store, so the default configuration verifies against roots that will not
// contain the database's issuer. Supply a configuration whose RootCAs hold
// the regional or global RDS bundle, which AWS publishes and rotates and
// which is therefore the caller's to keep current rather than this package's
// to embed. See WithRootCAs for the common case.
//
// ServerName is set to the endpoint's host if it is empty.
func WithTLSConfig(c *tls.Config) Option {
	return func(o *options) { o.tlsConfig = c }
}

// WithRootCAs verifies the database against pem, an RDS certificate bundle
// in PEM form, which is the usual way to meet what WithTLSConfig describes.
// A bundle that holds no certificate is reported by the function that opens
// the store, an Option having no way to fail.
func WithRootCAs(pem []byte) Option {
	return func(o *options) { o.rootCAs = pem }
}

// WithPassword authenticates with a password instead of an IAM token, for a
// database that does not have IAM authentication enabled. The password is
// used as given; no token is generated and the AWS credentials are unused.
func WithPassword(password string) Option {
	return func(o *options) {
		o.password, o.usePass = password, true
	}
}

// WithConnectionLimits sets the limits applied to the underlying *sql.DB, see
// sql.DB.SetMaxOpenConns and sql.DB.SetMaxIdleConns. Values that are not
// positive leave the database/sql defaults in place.
func WithConnectionLimits(maxOpen, maxIdle int) Option {
	return func(o *options) { o.maxOpen, o.maxIdle = maxOpen, maxIdle }
}

func newOptions(opts []Option) options {
	var o options
	for _, fn := range opts {
		fn(&o)
	}
	return o
}

// storeSchema returns the schema configured, or the default.
func (o options) storeSchema() sqlstore.Schema {
	if o.schema != nil {
		return *o.schema
	}
	return sqlstore.DefaultSchema()
}

// tlsFor returns the TLS configuration to use, with ServerName filled in.
func (o options) tlsFor(host string) (*tls.Config, error) {
	var c *tls.Config
	switch {
	case o.tlsConfig != nil:
		c = o.tlsConfig.Clone()
	case o.rootCAs != nil:
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(o.rootCAs) {
			return nil, errors.New("rdsstore: WithRootCAs was given no PEM encoded certificate")
		}
		c = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	default:
		c = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	if c.ServerName == "" {
		c.ServerName = host
	}
	return c, nil
}

// Store is an objstore.Store on an RDS or Aurora database. It owns the
// *sql.DB it was built with and must be closed when it is no longer needed.
type Store struct {
	*sqlstore.Store
	db *sql.DB
	// pool is the pgx pool this Store created and must close, and is nil for
	// a Store over a pool the caller owns: closing a *sql.DB opened from a
	// pgx pool does not close the pool.
	pool         *dbpool.Pool
	mysqlTLSName string
}

// DB returns the database the store uses, for a caller that wants to apply
// the store's CreateTableDDL with its own migrations, or to inspect the
// pool's statistics.
func (s *Store) DB() *sql.DB {
	return s.db
}

// Close closes the underlying database, releasing its connections.
// Operations on the store after it fail. A pool passed to NewFromPool is left
// open, being the caller's.
func (s *Store) Close() error {
	err := s.db.Close()
	if s.pool != nil {
		s.pool.Close()
	}
	if s.mysqlTLSName != "" {
		mysql.DeregisterTLSConfig(s.mysqlTLSName)
	}
	return err
}

// newStore wraps db, applying the connection limits and building the store.
func newStore(db *sql.DB, pool *dbpool.Pool, d sqlstore.Dialect, o options) (*Store, error) {
	if o.maxOpen > 0 {
		db.SetMaxOpenConns(o.maxOpen)
	}
	if o.maxIdle > 0 {
		db.SetMaxIdleConns(o.maxIdle)
	}
	s, err := sqlstore.New(db, d, o.storeSchema(), o.store...)
	if err != nil {
		db.Close()
		if pool != nil {
			pool.Close()
		}
		return nil, err
	}
	return &Store{Store: s, db: db, pool: pool}, nil
}

// NewMySQL returns a Store on an RDS or Aurora MySQL database. Each new
// connection is authenticated with a freshly generated IAM token unless
// WithPassword is used.
//
// The table is not created: create it with the migrations that manage the
// enclosing schema, which may apply the store's CreateTableDDL, or call
// CreateTable for a table the caller owns outright. The store's Check
// verifies a table created some other way.
func NewMySQL(ctx context.Context, cfg aws.Config, p Params, opts ...Option) (*Store, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	o := newOptions(opts)
	c, err := newMySQLConnector(cfg, p, o)
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(c)
	// Fail here rather than on the first operation: a misconfigured
	// endpoint, an unauthorized user or a certificate that does not verify
	// are all worth reporting to whoever opened the store.
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		mysql.DeregisterTLSConfig(c.base.TLSConfig)
		return nil, fmt.Errorf("rdsstore: connect to %s as %s: %w", p.Endpoint, p.User, err)
	}
	s, err := newStore(db, nil, sqlstore.MySQL(), o)
	if err != nil {
		mysql.DeregisterTLSConfig(c.base.TLSConfig)
		return nil, err
	}
	s.mysqlTLSName = c.base.TLSConfig
	return s, nil
}

// mysqlTLSConfig is the prefix under which each connector's TLS configuration
// is registered with the MySQL driver, which refers to it by name in its DSN.
const mysqlTLSConfig = "cloudeng.io/aws/rds/rdsstore"

var mysqlTLSSeq atomic.Uint64

// mysqlConnector generates a token for each connection it opens. The MySQL
// protocol authenticates once, when the connection is established, so a
// connection outlives the token that opened it and only a new connection
// needs a new one.
type mysqlConnector struct {
	cfg    aws.Config
	params Params
	base   *mysql.Config
	region string
	iam    bool
}

func newMySQLConnector(cfg aws.Config, p Params, o options) (*mysqlConnector, error) {
	tc, err := o.tlsFor(p.host())
	if err != nil {
		return nil, err
	}
	// The driver refers to a TLS configuration by name in a global registry,
	// so each connector registers its own unique name.
	tlsName := fmt.Sprintf("%s/%s/%d", mysqlTLSConfig, p.host(), mysqlTLSSeq.Add(1))
	if err := mysql.RegisterTLSConfig(tlsName, tc); err != nil {
		return nil, fmt.Errorf("rdsstore: TLS configuration: %w", err)
	}
	base := mysql.NewConfig()
	base.Net = "tcp"
	base.Addr = p.Endpoint
	base.User = p.User
	base.DBName = p.Database
	base.TLSConfig = tlsName
	// An IAM token is presented as a cleartext password, which the driver
	// refuses to send unless asked to; it is safe here only because the
	// connection is encrypted, which the TLS configuration above ensures.
	base.AllowCleartextPasswords = !o.usePass
	base.AllowNativePasswords = true
	base.ParseTime = true
	if o.usePass {
		base.Passwd = o.password
	}
	return &mysqlConnector{
		cfg:    cfg,
		params: p,
		base:   base,
		region: p.region(cfg),
		iam:    !o.usePass,
	}, nil
}

// Connect implements driver.Connector.
func (c *mysqlConnector) Connect(ctx context.Context) (driver.Conn, error) {
	cfg := c.base.Clone()
	if c.iam {
		token, err := auth.BuildAuthToken(ctx, c.params.Endpoint, c.region, c.params.User, c.cfg.Credentials)
		if err != nil {
			return nil, fmt.Errorf("rdsstore: IAM token for %s as %s: %w",
				c.params.Endpoint, c.params.User, err)
		}
		cfg.Passwd = token
	}
	conn, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, fmt.Errorf("rdsstore: mysql connector: %w", err)
	}
	return conn.Connect(ctx)
}

// Driver implements driver.Connector.
func (c *mysqlConnector) Driver() driver.Driver {
	return &mysql.MySQLDriver{}
}

// NewPostgres returns a Store on an RDS or Aurora PostgreSQL database,
// reached through a pgx pool that generates a fresh IAM token for each
// connection, as NewMySQL does.
//
// The pool's connections are retired before their tokens expire, since pgx
// reconnects on its own and a reconnection needs a token that is still
// valid.
func NewPostgres(ctx context.Context, cfg aws.Config, p Params, opts ...Option) (*Store, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	o := newOptions(opts)
	host, port, _ := net.SplitHostPort(p.Endpoint)
	conn := fmt.Sprintf("postgres://%s:%s", host, port)
	poolConfig, err := dbpool.ConfigWithOverrides(conn, p.Database, p.User, host, 0)
	if err != nil {
		return nil, fmt.Errorf("rdsstore: %w", err)
	}
	tc, err := o.tlsFor(host)
	if err != nil {
		return nil, err
	}
	poolConfig.ConnConfig.TLSConfig = tc
	if o.maxOpen > 0 {
		poolConfig.MaxConns = int32(min(o.maxOpen, 1<<30)) //nolint:gosec // G115: clamped.
	}
	popts := []dbpool.Option{dbpool.WithAWSConfig(cfg)}
	if o.usePass {
		poolConfig.ConnConfig.Password = o.password
	} else {
		popts = append(popts, dbpool.WithTokenGenerator(
			TokenGenerator(p), DefaultTokenExpiration))
	}
	pool, err := dbpool.NewConnectionPool(ctx, poolConfig, popts...)
	if err != nil {
		return nil, fmt.Errorf("rdsstore: connect to %s as %s: %w", p.Endpoint, p.User, err)
	}
	return newStore(stdlib.OpenDBFromPool(pool.Pool), pool, sqlstore.Postgres(), o)
}

// TokenGenerator returns a dbpool.TokenGenerator that builds an RDS IAM
// authentication token for p, so that a caller assembling its own pool, or
// using one for more than this store, authenticates it the same way. It is
// the RDS counterpart of dsql.TokenGenerator.
func TokenGenerator(p Params) dbpool.TokenGenerator {
	return func(ctx context.Context, cfg aws.Config) (string, error) {
		return auth.BuildAuthToken(ctx, p.Endpoint, p.region(cfg), p.User, cfg.Credentials)
	}
}

// NewFromPool returns a Store on the database reached by pool, which the
// returned Store does not own: closing it closes the *sql.DB wrapped around
// the pool, and the caller remains responsible for the pool itself.
//
// It is how an Aurora DSQL cluster is used, since DSQL's tokens and endpoint
// are built by cloudeng.io/aws/rds/dsql rather than by RDS IAM:
//
//	pool, err := dbpool.NewConnectionPool(ctx, poolConfig,
//		dbpool.WithServerName(endpoint),
//		dbpool.WithTokenGenerator(dsql.TokenGenerator(endpoint, true), time.Hour))
//	store, err := rdsstore.NewFromPool(pool)
//
// The Postgres dialect is used, DSQL being PostgreSQL compatible. The store
// issues no transactions and does not depend on SELECT ... FOR UPDATE, both
// of which DSQL restricts.
func NewFromPool(pool *dbpool.Pool, opts ...Option) (*Store, error) {
	if pool == nil || pool.Pool == nil {
		return nil, errors.New("rdsstore: nil pool")
	}
	return newStore(stdlib.OpenDBFromPool(pool.Pool), nil, sqlstore.Postgres(), newOptions(opts))
}
