// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/migrations"
)

// openAt opens a database in dataDir migrated to the given schema version.
func openAt(t *testing.T, dataDir string, version int64) *sql.DB {
	t.Helper()
	conn, err := Open(t.Context(), dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	provider, err := goose.NewProvider(goose.DialectSQLite3, conn, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(t.Context(), version); err != nil {
		t.Fatal(err)
	}
	return conn
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func queryString(t *testing.T, path, query string) string {
	t.Helper()
	conn, err := openPath(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var got string
	if err := conn.QueryRowContext(t.Context(), query).Scan(&got); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return got
}

// Migration 12 drops the password hashes: the snapshot must still have them.
func TestUpgradeSnapshotsBeforeMigrating(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	conn := openAt(t, dataDir, 11)
	if _, err := conn.Exec(`INSERT INTO users (id, username, display_name, password_hash, role, password_changed_at, created_at, theme, avatar_hue)
		VALUES (1, 'alice', 'Alice', 'old-hash', 'admin', 0, 5, 'dark', 7)`); err != nil {
		t.Fatal(err)
	}
	applied, snapshot, err := Upgrade(t.Context(), conn, dataDir)
	if err != nil || applied == 0 {
		t.Fatalf("Upgrade = %d, %v", applied, err)
	}
	if want := filepath.Join(BackupDir(dataDir), "pre-migration-v11.db"); snapshot != want {
		t.Fatalf("snapshot = %q, want %q", snapshot, want)
	}
	if _, err := conn.Exec(`SELECT password_hash FROM users`); err == nil {
		t.Fatal("the live database was not migrated")
	}
	info, err := os.Stat(snapshot)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("snapshot mode = %v, %v; want 0600", info.Mode(), err)
	}
	if got := queryString(t, snapshot, `SELECT password_hash FROM users`); got != "old-hash" {
		t.Fatalf("snapshot has password_hash %q", got)
	}

	// Nothing pending: no new copy.
	if applied, snapshot, err := Upgrade(t.Context(), conn, dataDir); err != nil || applied != 0 || snapshot != "" {
		t.Fatalf("second Upgrade = %d, %q, %v", applied, snapshot, err)
	}
}

func TestUpgradeOfNewDatabaseMakesNoSnapshot(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	conn, err := Open(t.Context(), dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	applied, snapshot, err := Upgrade(t.Context(), conn, dataDir)
	if err != nil || applied == 0 || snapshot != "" {
		t.Fatalf("Upgrade = %d, %q, %v", applied, snapshot, err)
	}
	if _, err := os.Stat(BackupDir(dataDir)); !os.IsNotExist(err) {
		t.Fatalf("backup dir: %v, want none", err)
	}
}

func TestUpgradeStopsWhenTheSnapshotFails(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	conn := openAt(t, dataDir, 11)
	// A file in place of the directory makes every write to it fail.
	if err := os.WriteFile(BackupDir(dataDir), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if applied, _, err := Upgrade(t.Context(), conn, dataDir); err == nil || applied != 0 {
		t.Fatalf("Upgrade = %d, %v; want an error and nothing applied", applied, err)
	}
	if _, err := conn.Exec(`SELECT password_hash FROM users`); err != nil {
		t.Fatalf("the database was migrated without a snapshot: %v", err)
	}
}

// A migration that fails on every restart must not add a copy each time.
func TestSnapshotsOfOneSchemaVersionReplaceEachOther(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	conn := openAt(t, dataDir, 11)
	// The first statement of migration 12 now fails.
	if _, err := conn.Exec(`ALTER TABLE users ADD COLUMN kratos_id TEXT`); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, snapshot, err := Upgrade(t.Context(), conn, dataDir); err == nil || snapshot == "" {
			t.Fatalf("Upgrade = %q, %v; want a snapshot and an error", snapshot, err)
		}
	}
	if got := names(t, BackupDir(dataDir)); !slices.Equal(got, []string{"pre-migration-v11.db"}) {
		t.Fatalf("backups = %v", got)
	}
}

func TestBackupWhileWriting(t *testing.T) {
	t.Parallel()
	conn := openTemp(t)
	if _, err := Migrate(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	// Each transaction writes a pair, so a torn copy would hold an odd count.
	ctx, stop := context.WithCancel(t.Context())
	written := make(chan error, 1)
	started := make(chan struct{})
	go func() {
		for i := 0; ; i++ {
			tx, err := conn.Begin()
			if err != nil {
				written <- err
				return
			}
			for _, side := range []string{"a", "b"} {
				if _, err := tx.Exec(`INSERT INTO settings (key, value, updated_at) VALUES (?, 'x', 0)`, fmt.Sprint(side, i)); err != nil {
					_ = tx.Rollback()
					written <- err
					return
				}
			}
			if err := tx.Commit(); err != nil {
				written <- err
				return
			}
			if i == 0 {
				close(started)
			}
			if ctx.Err() != nil {
				written <- nil
				return
			}
		}
	}()
	<-started
	dir := t.TempDir()
	for i := range 5 {
		path, err := Backup(t.Context(), conn, dir, time.Unix(int64(i), 0), 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := queryString(t, path, `SELECT COUNT(*) > 0 AND COUNT(*) % 2 = 0 FROM settings`); got != "1" {
			t.Fatalf("%s is not a consistent copy", path)
		}
	}
	stop()
	if err := <-written; err != nil {
		t.Fatalf("the backup disturbed a writer: %v", err)
	}
}

func TestBackupKeep(t *testing.T) {
	t.Parallel()
	conn := openTemp(t)
	dir := t.TempDir()
	touch := func(name string, age time.Duration) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	touch("ggl-20260101T000000Z.db", 3*time.Hour)
	touch("ggl-20260102T000000Z.db", 2*time.Hour)
	touch("ggl-mine.db", 100*time.Hour)             // not made by this command
	touch("pre-migration-v3.db", 100*time.Hour)     // its own retention
	touch("ggl-a.db.123.partial", 2*time.Hour)      // left by a killed process
	touch("ggl-b.db.456.partial", time.Duration(0)) // maybe still being written

	path, err := Backup(t.Context(), conn, dir, time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC), 2)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "ggl-20260103T000000Z.db"); path != want {
		t.Fatalf("path = %q, want %q", path, want)
	}
	want := []string{"ggl-20260102T000000Z.db", "ggl-20260103T000000Z.db", "ggl-b.db.456.partial", "ggl-mine.db", "pre-migration-v3.db"}
	if got := names(t, dir); !slices.Equal(got, want) {
		t.Fatalf("files = %v, want %v", got, want)
	}
}

func TestFailedSnapshotLeavesNothing(t *testing.T) {
	t.Parallel()
	conn := openTemp(t)
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := Snapshot(ctx, conn, filepath.Join(dir, "x.db")); err == nil {
		t.Fatal("want an error")
	}
	if got := names(t, dir); len(got) != 0 {
		t.Fatalf("files = %v, want none", got)
	}
}
