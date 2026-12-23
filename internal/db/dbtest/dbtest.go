// SPDX-License-Identifier: AGPL-3.0-or-later

// Package dbtest gives tests a migrated database.
package dbtest

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db"
)

// template is the file of an empty migrated database. Running every migration
// takes far longer than copying the result, so each test binary does it once.
var template = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "ggl-dbtest-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	ctx := context.Background()
	conn, err := db.Open(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if _, err := db.Migrate(ctx, conn); err != nil {
		return nil, err
	}
	copied := filepath.Join(dir, "template.db")
	if err := db.Snapshot(ctx, conn, copied); err != nil {
		return nil, err
	}
	return os.ReadFile(copied) //nolint:gosec // G304: a file this function just wrote
})

// Open returns a migrated, empty database of its own for the test and closes
// it when the test ends.
func Open(t testing.TB) *sql.DB {
	t.Helper()
	raw, err := template()
	if err != nil {
		t.Fatalf("dbtest: %v", err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, db.FileName), raw, 0o600); err != nil {
		t.Fatalf("dbtest: %v", err)
	}
	conn, err := db.Open(context.Background(), dir)
	if err != nil {
		t.Fatalf("dbtest: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}
