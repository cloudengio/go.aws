// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package rdsstore

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"database/sql/driver"
	"encoding/pem"
	"math/big"
	"testing"
	"time"
)

// selfSignedPEM returns a PEM encoded certificate, standing in for an RDS
// certificate bundle: only that it parses and lands in the pool is checked,
// so it need not resemble Amazon's.
func selfSignedPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "rdsstore test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func init() {
	sql.Register("rdsstore-unused", unusedDriver{})
}

// unusedDriver is a driver that refuses to connect, for a *sql.DB that a test
// needs only in order to build a store whose statements it inspects.
type unusedDriver struct{}

func (unusedDriver) Open(string) (driver.Conn, error) {
	return nil, driver.ErrBadConn
}

// placeholderDB returns a *sql.DB that cannot be used, sql.Open not having
// connected to anything yet.
func placeholderDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("rdsstore-unused", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// ping is used by the live tests to check that a database is reachable
// before they run against it.
func ping(ctx context.Context, db *sql.DB) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return db.PingContext(ctx)
}
