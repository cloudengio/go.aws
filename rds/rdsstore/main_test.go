// Copyright 2026 cloudeng llc. All rights reserved.
// Use of this source code is governed by the Apache-2.0
// license that can be found in the LICENSE file.

package rdsstore

// TestMain starts the databases that the live tests need, so that CI
// exercises the SQL that sqlstore issues against the engines it was written
// for rather than only against a fake driver.
//
// They run in containers via gnomock, as the localstack services in
// cloudeng.io/aws/awstestutil do, and on the same terms: see
// containersAvailable for where that is possible. Where it is not, or where
// the images cannot be pulled, the live tests skip, which is also what
// happens when nothing starts them at all.
//
// A database of the caller's own takes precedence: with RDSSTORE_MYSQL_DSN or
// RDSSTORE_POSTGRES_DSN already set, no container is started for that engine
// and the tests use what the variable names, which is how they are pointed at
// an Aurora cluster.

import (
	"fmt"
	"os"
	"runtime"
	"testing"

	"cloudeng.io/cicd"
	"github.com/orlangure/gnomock"
	"github.com/orlangure/gnomock/preset/mysql"
	"github.com/orlangure/gnomock/preset/postgres"
)

const (
	mysqlDSNEnv    = "RDSSTORE_MYSQL_DSN"
	postgresDSNEnv = "RDSSTORE_POSTGRES_DSN"
)

// database credentials for the containers, which are reachable only from this
// test and so need nothing better.
const (
	testUser     = "objstore"
	testPassword = "objstore"
	testDatabase = "objstore"
)

func TestMain(m *testing.M) {
	var containers []*gnomock.Container
	if containersAvailable() {
		containers = startDatabases()
	}
	code := m.Run()
	for _, c := range containers {
		// Reported but not fatal: the tests have already run, and a
		// container that will not stop is the environment's problem rather
		// than a test failure.
		if err := gnomock.Stop(c); err != nil {
			fmt.Fprintf(os.Stderr, "rdsstore: stopping %s: %v\n", c.ID, err)
		}
	}
	os.Exit(code)
}

// containersAvailable reports whether this platform can run the database
// containers. Linux runners have a Docker daemon enabled at boot. macOS
// reaches one through Colima, which needs nested virtualization and so cannot
// be relied on in a CI guest, but is usually there on a developer's machine.
// Windows has no daemon for Linux containers.
func containersAvailable() bool {
	switch runtime.GOOS {
	case "linux":
		return true
	case "darwin":
		return !cicd.IsGitHubActions()
	}
	return false
}

// startDatabases starts a container for each engine whose DSN is not already
// in the environment, and sets that DSN to point at it. A failure to start
// one is reported and left to the live tests to skip over: an image that
// cannot be pulled must not fail the tests that need no database.
func startDatabases() []*gnomock.Container {
	var containers []*gnomock.Container
	if os.Getenv(mysqlDSNEnv) == "" {
		p := mysql.Preset(
			mysql.WithUser(testUser, testPassword),
			mysql.WithDatabase(testDatabase),
		)
		if c, err := start("mysql", p); err == nil {
			containers = append(containers, c)
			// The driver's own DSN syntax, see go-sql-driver/mysql.
			os.Setenv(mysqlDSNEnv, fmt.Sprintf("%s:%s@tcp(%s)/%s",
				testUser, testPassword, c.DefaultAddress(), testDatabase))
		}
	}
	if os.Getenv(postgresDSNEnv) == "" {
		p := postgres.Preset(
			postgres.WithUser(testUser, testPassword),
			postgres.WithDatabase(testDatabase),
		)
		if c, err := start("postgres", p); err == nil {
			containers = append(containers, c)
			os.Setenv(postgresDSNEnv, fmt.Sprintf("postgres://%s:%s@%s/%s?sslmode=disable",
				testUser, testPassword, c.DefaultAddress(), testDatabase))
		}
	}
	return containers
}

func start(name string, p gnomock.Preset) (*gnomock.Container, error) {
	c, err := gnomock.Start(p)
	if err != nil {
		fmt.Fprintf(os.Stderr, "rdsstore: no %s container, its live tests will skip: %v\n", name, err)
		return nil, err
	}
	return c, nil
}
