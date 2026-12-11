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
	"strings"
	"testing"

	"cloudeng.io/file/objstore/sqlstore"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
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
	c, err := newMySQLConnector(testConfig(), p, newOptions(nil))
	if err != nil {
		t.Fatal(err)
	}
	mc := c.(*mysqlConnector)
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
	c, err = newMySQLConnector(testConfig(), p, newOptions([]Option{WithPassword("hunter2")}))
	if err != nil {
		t.Fatal(err)
	}
	mc = c.(*mysqlConnector)
	switch {
	case mc.iam:
		t.Error("IAM authentication was used despite WithPassword")
	case mc.base.Passwd != "hunter2":
		t.Errorf("Passwd = %q, want the password given", mc.base.Passwd)
	case mc.base.AllowCleartextPasswords:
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
}

// Store options reach sqlstore, which is what makes the table configurable
// for an enclosing schema.
func TestStoreOptionsReachSQLStore(t *testing.T) {
	o := newOptions([]Option{WithStoreOptions(
		sqlstore.WithTable("accounts.tokens"),
		sqlstore.WithKeyColumn("token_id"),
	)})
	s, err := sqlstore.New(placeholderDB(t), sqlstore.MySQL(), o.store...)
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
}
