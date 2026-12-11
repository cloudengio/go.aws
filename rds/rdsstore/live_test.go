// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package rdsstore

// These tests run the objstore conformance suite against a real database,
// which is the only way to confirm what the rest of the tests have to take on
// trust: that MySQL and PostgreSQL behave as sqlstore's statements assume.
// Each is skipped unless its DSN is in the environment, so that the package
// remains testable without one:
//
//	RDSSTORE_MYSQL_DSN='user:password@tcp(127.0.0.1:3306)/test' go test ./rds/rdsstore/
//	RDSSTORE_POSTGRES_DSN='postgres://user:password@127.0.0.1:5432/test' go test ./rds/rdsstore/
//
// A local MySQL or PostgreSQL serves, as does an RDS or Aurora endpoint
// reachable from where the test runs; for an IAM authenticated cluster, open
// the store with NewMySQL or NewPostgres instead, there being no DSN to give.

import (
	"database/sql"
	"fmt"
	"os"
	"testing"

	"cloudeng.io/file/objstore"
	"cloudeng.io/file/objstore/objstoretest"
	"cloudeng.io/file/objstore/sqlstore"
	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// liveStores returns a function that creates an empty store over db, for the
// conformance suite: the table is created once and emptied for each sub-test,
// each of which requires a store with nothing in it.
func liveStores(t *testing.T, db *sql.DB, d sqlstore.Dialect, opts ...sqlstore.Option) func(*testing.T) objstore.Store {
	t.Helper()
	// A table of this test's own, so that a database holding the application's
	// store is not disturbed by running the suite against it.
	opts = append([]sqlstore.Option{sqlstore.WithTable("objstore_conformance_test")}, opts...)
	s, err := sqlstore.New(db, d, opts...)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTable(t.Context()); err != nil {
		t.Fatal(err)
	}
	return func(t *testing.T) objstore.Store {
		if _, err := db.ExecContext(t.Context(), "DELETE FROM objstore_conformance_test"); err != nil {
			t.Fatal(err)
		}
		s, err := sqlstore.New(db, d, opts...)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
}

// liveDB opens the database named by the environment, skipping the test if it
// is not set or not reachable.
func liveDB(t *testing.T, env, driver string) *sql.DB {
	t.Helper()
	dsn := os.Getenv(env)
	if dsn == "" {
		t.Skipf("%s is not set", env)
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatalf("%s: %v", env, err)
	}
	if err := ping(t.Context(), db); err != nil {
		db.Close()
		t.Skipf("%s is set but the database is not reachable: %v", env, err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestLiveMySQL(t *testing.T) {
	db := liveDB(t, "RDSSTORE_MYSQL_DSN", "mysql")
	objstoretest.Run(t, liveStores(t, db, sqlstore.MySQL()))
}

func TestLivePostgres(t *testing.T) {
	db := liveDB(t, "RDSSTORE_POSTGRES_DSN", "pgx")
	objstoretest.Run(t, liveStores(t, db, sqlstore.Postgres()))
}

// The scope the store claims is global, so two Stores over one table must
// exclude each other. Two *sql.DB are used rather than two Stores over one,
// so that nothing is shared but the table itself.
func TestLiveScope(t *testing.T) {
	for _, tc := range []struct {
		env, driver string
		dialect     sqlstore.Dialect
	}{
		{"RDSSTORE_MYSQL_DSN", "mysql", sqlstore.MySQL()},
		{"RDSSTORE_POSTGRES_DSN", "pgx", sqlstore.Postgres()},
	} {
		t.Run(tc.dialect.Name(), func(t *testing.T) {
			first := liveDB(t, tc.env, tc.driver)
			second := liveDB(t, tc.env, tc.driver)
			objstoretest.RunScope(t, func(t *testing.T) (objstore.Store, objstore.Store) {
				newFirst := liveStores(t, first, tc.dialect)
				s1 := newFirst(t)
				s2, err := sqlstore.New(second, tc.dialect,
					sqlstore.WithTable("objstore_conformance_test"))
				if err != nil {
					t.Fatal(err)
				}
				return s1, s2
			})
		})
	}
}

// Object keys are case sensitive, which the engine must agree with: MySQL's
// default collation is case insensitive, so a VARCHAR key column would make
// "a" and "A" one object. Nothing in the conformance suite uses two keys
// differing only in case, so this is checked here.
func TestLiveKeysAreCaseSensitive(t *testing.T) {
	for _, tc := range []struct {
		env, driver string
		dialect     sqlstore.Dialect
	}{
		{"RDSSTORE_MYSQL_DSN", "mysql", sqlstore.MySQL()},
		{"RDSSTORE_POSTGRES_DSN", "pgx", sqlstore.Postgres()},
	} {
		t.Run(tc.dialect.Name(), func(t *testing.T) {
			ctx := t.Context()
			db := liveDB(t, tc.env, tc.driver)
			s := liveStores(t, db, tc.dialect)(t)
			if _, err := s.Put(ctx, "Key", []byte("upper"), objstore.PutOptions{}); err != nil {
				t.Fatal(err)
			}
			// IfAbsent must be satisfied: a differently cased key is a
			// different object, not an existing one.
			if _, err := s.Put(ctx, "key", []byte("lower"), objstore.PutOptions{IfAbsent: true}); err != nil {
				t.Fatalf(`Put("key") with IfAbsent after Put("Key"): %v`, err)
			}
			for key, want := range map[string]string{"Key": "upper", "key": "lower"} {
				got, _, err := s.Get(ctx, key)
				if err != nil {
					t.Fatalf("Get(%q): %v", key, err)
				}
				if string(got) != want {
					t.Errorf("Get(%q) = %q, want %q", key, got, want)
				}
			}
		})
	}
}

// The DDL must be accepted by the engine it was written for, which is worth
// checking on its own: a store whose table cannot be created fails nowhere
// near the mistake.
func TestLiveDDL(t *testing.T) {
	for _, tc := range []struct {
		env, driver string
		dialect     sqlstore.Dialect
	}{
		{"RDSSTORE_MYSQL_DSN", "mysql", sqlstore.MySQL()},
		{"RDSSTORE_POSTGRES_DSN", "pgx", sqlstore.Postgres()},
	} {
		t.Run(tc.dialect.Name(), func(t *testing.T) {
			db := liveDB(t, tc.env, tc.driver)
			ctx := t.Context()
			for i, opts := range [][]sqlstore.Option{
				nil,
				{sqlstore.WithUpdatedColumn("")},
				{sqlstore.WithKeyColumn("k"), sqlstore.WithValueColumn("v"),
					sqlstore.WithVersionColumn("ver"), sqlstore.WithKeyLength(700)},
			} {
				table := fmt.Sprintf("objstore_ddl_test_%d", i)
				opts = append([]sqlstore.Option{sqlstore.WithTable(table)}, opts...)
				s, err := sqlstore.New(db, tc.dialect, opts...)
				if err != nil {
					t.Fatal(err)
				}
				if err := s.CreateTable(ctx); err != nil {
					t.Errorf("%s:\n%s", err, s.CreateTableDDL())
				}
				if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS "+table); err != nil {
					t.Error(err)
				}
			}
		})
	}
}
