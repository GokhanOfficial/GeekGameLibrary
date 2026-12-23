// SPDX-License-Identifier: AGPL-3.0-or-later

// Package db opens the SQLite database and applies embedded migrations.
package db

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite" // registers the "sqlite" driver

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/migrations"
)

// FileName is the database file name inside the data directory.
const FileName = "ggl.db"

// Open creates the data directory if needed and opens <dataDir>/ggl.db with
// WAL, a 5s busy timeout, enforced foreign keys and synchronous=NORMAL applied
// to every pooled connection.
func Open(ctx context.Context, dataDir string) (*sql.DB, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	return openPath(ctx, filepath.Join(dataDir, FileName))
}

func openPath(ctx context.Context, path string) (*sql.DB, error) {
	q := url.Values{}
	for _, p := range []string{
		"journal_mode(WAL)",
		"busy_timeout(5000)",
		"foreign_keys(1)",
		"synchronous(NORMAL)",
		"cache_size(-16000)",
		"temp_store(MEMORY)",
	} {
		q.Add("_pragma", p)
	}
	// Write transactions take the lock up front so busy_timeout applies
	// instead of failing on a read-to-write upgrade.
	q.Set("_txlock", "immediate")
	dsn := (&url.URL{Scheme: "file", Path: path, RawQuery: q.Encode()}).String()

	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	// Every connection keeps its own page cache. A burst may use several, but
	// afterwards they are closed so an idle server gives the memory back.
	conn.SetMaxOpenConns(8)
	conn.SetMaxIdleConns(2)
	conn.SetConnMaxIdleTime(time.Minute)
	if err := conn.PingContext(ctx); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("open database: %w", err)
	}
	return conn, nil
}

// Upgrade is Migrate for a real data directory: when an existing database has
// pending migrations, it is copied to the backup directory first. snapshot is
// the path of that copy, or empty when none was needed. A failed copy stops the
// upgrade, because migrations can drop data.
func Upgrade(ctx context.Context, conn *sql.DB, dataDir string) (applied int, snapshot string, err error) {
	provider, err := goose.NewProvider(goose.DialectSQLite3, conn, migrations.FS)
	if err != nil {
		return 0, "", fmt.Errorf("init migrations: %w", err)
	}
	version, err := provider.GetDBVersion(ctx)
	if err != nil {
		return 0, "", fmt.Errorf("read schema version: %w", err)
	}
	pending, err := provider.HasPending(ctx)
	if err != nil {
		return 0, "", fmt.Errorf("list pending migrations: %w", err)
	}
	if !pending {
		return 0, "", nil
	}
	dir := BackupDir(dataDir)
	if version > 0 { // 0 is a new database
		// One file per schema version, so a migration that fails on every
		// restart cannot fill the disk.
		snapshot = filepath.Join(dir, fmt.Sprintf("%s%d.db", preMigrationPrefix, version))
		if err := Snapshot(ctx, conn, snapshot); err != nil {
			return 0, "", fmt.Errorf("back up before migrating from schema version %d: %w", version, err)
		}
	}
	applied, err = Migrate(ctx, conn)
	if err != nil {
		return applied, snapshot, err
	}
	if err := prune(dir, preMigrationName, preMigrationKeep); err != nil {
		return applied, snapshot, fmt.Errorf("remove old backups: %w", err)
	}
	return applied, snapshot, nil
}

// Migrate applies all pending embedded goose migrations and returns how many
// were applied.
func Migrate(ctx context.Context, conn *sql.DB) (int, error) {
	provider, err := goose.NewProvider(goose.DialectSQLite3, conn, migrations.FS)
	if err != nil {
		return 0, fmt.Errorf("init migrations: %w", err)
	}
	results, err := provider.Up(ctx)
	if err != nil {
		return 0, fmt.Errorf("apply migrations: %w", err)
	}
	return len(results), nil
}
