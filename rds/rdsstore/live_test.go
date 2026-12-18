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
	"errors"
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
func liveStores(t *testing.T, db *sql.DB, d sqlstore.Dialect) func(*testing.T) objstore.Store {
	t.Helper()
	s, err := sqlstore.New(db, d, conformanceSchema())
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
		s, err := sqlstore.New(db, d, conformanceSchema())
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
}

// liveStore returns an empty sqlstore.Store, for the tests that need its
// methods beyond objstore.Store's.
func liveStore(t *testing.T, db *sql.DB, d sqlstore.Dialect) *sqlstore.Store {
	t.Helper()
	s, ok := liveStores(t, db, d)(t).(*sqlstore.Store)
	if !ok {
		t.Fatal("liveStores did not return a *sqlstore.Store")
	}
	return s
}

// conformanceSchema is a table of the tests' own, so that a database holding
// the application's store is not disturbed by running them against it.
func conformanceSchema() sqlstore.Schema {
	s := sqlstore.DefaultSchema()
	s.Table = "objstore_conformance_test"
	return s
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
				s2, err := sqlstore.New(second, tc.dialect, conformanceSchema())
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
			noUpdated := sqlstore.DefaultSchema()
			noUpdated.Updated = ""
			for i, schema := range []sqlstore.Schema{
				sqlstore.DefaultSchema(),
				noUpdated,
				{Key: "k", Value: "v", Version: "ver", Updated: "at", KeyLength: 700},
			} {
				table := fmt.Sprintf("objstore_ddl_test_%d", i)
				schema.Table = table
				s, err := sqlstore.New(db, tc.dialect, schema)
				if err != nil {
					t.Fatal(err)
				}
				if err := s.CreateTable(ctx); err != nil {
					t.Errorf("%s:\n%s", err, s.CreateTableDDL())
				} else if err := s.Check(ctx); err != nil {
					// The table the DDL creates must pass the check that
					// tables created otherwise are held to, which also
					// exercises the write statements against the engine.
					t.Errorf("Check: %v", err)
				}
				if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS "+table); err != nil {
					t.Error(err)
				}
			}
		})
	}
}

// A store used within a transaction, through With, must have its writes
// committed or rolled back with it.
func TestLivePostgresTransactions(t *testing.T) {
	ctx := t.Context()
	db := liveDB(t, "RDSSTORE_POSTGRES_DSN", "pgx")
	d := sqlstore.Postgres()
	s := liveStore(t, db, d)

	// Rolled back, then committed.
	for _, commit := range []bool{false, true} {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.With(tx).Put(ctx, "tx", []byte("v"), objstore.PutOptions{}); err != nil {
			t.Fatal(err)
		}
		if commit {
			err = tx.Commit()
		} else {
			err = tx.Rollback()
		}
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = s.Get(ctx, "tx")
		if commit && err != nil {
			t.Errorf("Get after commit: %v", err)
		}
		if !commit && !errors.Is(err, objstore.ErrNotExist) {
			t.Errorf("Get after rollback: got %v, want ErrNotExist", err)
		}
	}
}

// Two serializable transactions that each read the object and then replace
// it cannot both commit, and the failure must be recognized as a conflict
// from the error pgx actually returns, which is how a DSQL conflict is also
// reported, though DSQL does so at commit. A conflict is wrapped as
// ErrConflict only when the store's own statement reports it: the commit is
// the caller's.
func TestLivePostgresSerializationConflict(t *testing.T) {
	ctx := t.Context()
	db := liveDB(t, "RDSSTORE_POSTGRES_DSN", "pgx")
	d := sqlstore.Postgres()
	s := liveStore(t, db, d)
	if _, err := s.Put(ctx, "tx", []byte("v"), objstore.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	opts := &sql.TxOptions{Isolation: sql.LevelSerializable}
	tx1, err := db.BeginTx(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer tx1.Rollback() //nolint:errcheck
	tx2, err := db.BeginTx(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer tx2.Rollback() //nolint:errcheck
	s1, s2 := s.With(tx1), s.With(tx2)
	_, v1, err := s1.Get(ctx, "tx")
	if err != nil {
		t.Fatal(err)
	}
	_, v2, err := s2.Get(ctx, "tx")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s1.Put(ctx, "tx", []byte("1"), objstore.PutOptions{IfMatch: v1}); err != nil {
		t.Fatal(err)
	}
	if err := tx1.Commit(); err != nil {
		t.Fatal(err)
	}
	_, err = s2.Put(ctx, "tx", []byte("2"), objstore.PutOptions{IfMatch: v2})
	fromStore := err != nil
	if !fromStore {
		err = tx2.Commit()
	}
	// The store's own precondition is not what fails, the row still
	// holding v2 as far as tx2 can see: the database refuses the write.
	if !d.IsConflict(err) {
		t.Fatalf("second transaction: got %v, want a serialization failure", err)
	}
	if fromStore && !errors.Is(err, objstore.ErrConflict) {
		t.Errorf("second transaction: %v does not wrap ErrConflict", err)
	}
	t.Logf("conflict reported as: %v", err)
}
