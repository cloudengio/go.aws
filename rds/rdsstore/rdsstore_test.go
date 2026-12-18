// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package rdsstore

// These tests cover what can be checked without AWS or a database: the
// parameters, the TLS configuration, the MySQL connector's settings and the
// IAM token, which is signed locally and so needs no network. The store's own
// behaviour is covered by the conformance suite in
// cloudeng.io/file/objstore/objstoretest, which TestLiveMySQL runs when a
// database is available.

import (
	"crypto/tls"
	"strings"
	"testing"

	"cloudeng.io/aws/dbpool"
	"cloudeng.io/file/objstore/sqlstore"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/go-sql-driver/mysql"
)

func testParams() Params {
	return Params{
		Endpoint: "cluster.cluster-abc.us-east-2.rds.amazonaws.com:3306",
		User:     "app",
		Database: "appdb",
	}
}

func testConfig() aws.Config {
	return aws.Config{
		Region:      "us-east-2",
		Credentials: credentials.NewStaticCredentialsProvider("AKID", "SECRET", ""),
	}
}

func TestParamsValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    Params
	}{
		{"noEndpoint", Params{User: "u", Database: "d"}},
		{"noUser", Params{Endpoint: "h:3306", Database: "d"}},
		{"noDatabase", Params{Endpoint: "h:3306", User: "u"}},
		{"noPort", Params{Endpoint: "host", User: "u", Database: "d"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.p.validate(); err == nil {
				t.Error("accepted incomplete Params")
			}
		})
	}
	if err := testParams().validate(); err != nil {
		t.Errorf("rejected complete Params: %v", err)
	}
}

// The region falls back to the one the credentials were configured with,
// since the endpoint does not reliably carry it.
func TestRegionFallback(t *testing.T) {
	p := testParams()
	if got, want := p.region(testConfig()), "us-east-2"; got != want {
		t.Errorf("region = %q, want %q", got, want)
	}
	p.Region = "eu-west-1"
	if got, want := p.region(testConfig()), "eu-west-1"; got != want {
		t.Errorf("region = %q, want %q", got, want)
	}
}

// IAM authentication sends the token as a cleartext password, so the
// connection must be encrypted and the driver must be told to send it. Both
// are settings it is easy to lose in a refactor and impossible to notice
// without a live database, so they are asserted here.
func TestMySQLConnectorSettings(t *testing.T) {
	p := testParams()
	mc, err := newMySQLConnector(testConfig(), p, newOptions(nil))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mysql.DeregisterTLSConfig(mc.base.TLSConfig) })
	switch {
	case !mc.iam:
		t.Error("IAM authentication is not the default")
	case !mc.base.AllowCleartextPasswords:
		t.Error("the driver would refuse to send an IAM token")
	case mc.base.TLSConfig == "":
		t.Error("no TLS configuration: an IAM token would be sent in the clear")
	case mc.base.Addr != p.Endpoint:
		t.Errorf("Addr = %q, want %q", mc.base.Addr, p.Endpoint)
	case mc.base.DBName != p.Database:
		t.Errorf("DBName = %q, want %q", mc.base.DBName, p.Database)
	case mc.base.User != p.User:
		t.Errorf("User = %q, want %q", mc.base.User, p.User)
	case mc.base.Passwd != "":
		t.Error("a password was set for IAM authentication")
	}

	// WithPassword turns off both the token and the cleartext permission.
	mc2, err := newMySQLConnector(testConfig(), p, newOptions([]Option{WithPassword("hunter2")}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mysql.DeregisterTLSConfig(mc2.base.TLSConfig) })
	if mc2.base.TLSConfig == mc.base.TLSConfig {
		t.Errorf("two connectors for the same host share TLSConfig name %q", mc.base.TLSConfig)
	}
	switch {
	case mc2.iam:
		t.Error("IAM authentication was used despite WithPassword")
	case mc2.base.Passwd != "hunter2":
		t.Errorf("Passwd = %q, want the password given", mc2.base.Passwd)
	case mc2.base.AllowCleartextPasswords:
		t.Error("cleartext passwords are permitted for a password that is not a token")
	}
}

// The token is a locally signed URL, so this needs no network and is worth
// checking: a token for the wrong region or user fails only at connect time.
func TestIAMToken(t *testing.T) {
	ctx := t.Context()
	token, err := TokenGenerator(testParams())(ctx, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"cluster.cluster-abc.us-east-2.rds.amazonaws.com:3306",
		"Action=connect",
		"DBUser=app",
		"X-Amz-Credential=AKID",
		"us-east-2%2Frds-db%2Faws4_request",
		"X-Amz-Signature=",
	} {
		if !strings.Contains(token, want) {
			t.Errorf("token does not contain %q:\n%s", want, token)
		}
	}
}

func TestTLSConfig(t *testing.T) {
	host := "cluster.cluster-abc.us-east-2.rds.amazonaws.com"
	// The default verifies against the host's roots, which will not hold
	// Amazon's: usable only where the caller knows that is enough.
	c, err := newOptions(nil).tlsFor(host)
	if err != nil {
		t.Fatal(err)
	}
	if c.ServerName != host {
		t.Errorf("ServerName = %q, want %q", c.ServerName, host)
	}
	if c.InsecureSkipVerify {
		t.Error("verification is disabled by default")
	}

	// A bundle that holds nothing must be reported rather than silently
	// leaving the default roots in place.
	if _, err := newOptions([]Option{WithRootCAs([]byte("not a certificate"))}).tlsFor(host); err == nil {
		t.Error("accepted a PEM bundle with no certificate")
	}

	c, err = newOptions([]Option{WithRootCAs(selfSignedPEM(t))}).tlsFor(host)
	if err != nil {
		t.Fatal(err)
	}
	if c.RootCAs == nil {
		t.Fatal("RootCAs was not set")
	}
	if got := len(c.RootCAs.Subjects()); got != 1 { //nolint:staticcheck // SA1019: only the count is used.
		t.Errorf("RootCAs holds %d certificates, want 1", got)
	}

	// An explicit ServerName on WithTLSConfig must be preserved.
	c, err = newOptions([]Option{WithTLSConfig(&tls.Config{ServerName: "custom.example.com", MinVersion: tls.VersionTLS12})}).tlsFor(host)
	if err != nil {
		t.Fatal(err)
	}
	if c.ServerName != "custom.example.com" {
		t.Errorf("ServerName = %q, want custom.example.com", c.ServerName)
	}
}

// The schema reaches sqlstore, which is what makes the table configurable
// for an enclosing schema, and the default is sqlstore's.
func TestSchemaReachesSQLStore(t *testing.T) {
	if got := newOptions(nil).storeSchema(); got != sqlstore.DefaultSchema() {
		t.Errorf("default schema: got %+v", got)
	}
	schema := sqlstore.DefaultSchema()
	schema.Table, schema.Key = "accounts.tokens", "token_id"
	o := newOptions([]Option{WithSchema(schema)})
	s, err := sqlstore.New(placeholderDB(t), sqlstore.MySQL(), o.storeSchema(), o.store...)
	if err != nil {
		t.Fatal(err)
	}
	ddl := s.CreateTableDDL()
	for _, want := range []string{"`accounts`.`tokens`", "`token_id`"} {
		if !strings.Contains(ddl, want) {
			t.Errorf("DDL does not contain %q:\n%s", want, ddl)
		}
	}
}

func TestNewFromPoolErrors(t *testing.T) {
	if _, err := NewFromPool(nil); err == nil {
		t.Error("accepted a nil pool")
	}

	poolCfg, err := dbpool.ConfigWithOverrides("postgres://127.0.0.1:5432", "appdb", "app", "127.0.0.1", 5432)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := dbpool.NewConnectionPool(t.Context(), poolCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	s, err := NewFromPool(pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Store.Close: %v", err)
	}
	// Closing the Store must not close the caller-owned pool.
	if s.pool != nil {
		t.Error("Store.pool is non-nil for NewFromPool")
	}
}
