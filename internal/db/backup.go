// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	preMigrationPrefix = "pre-migration-v"
	preMigrationKeep   = 3
	// partialMaxAge is when an unfinished copy counts as left behind by a
	// killed process. SQLite keeps writing to a live one.
	partialMaxAge = 10 * time.Minute
)

var (
	backupName       = regexp.MustCompile(`^ggl-\d{8}T\d{6}Z\.db$`)
	preMigrationName = regexp.MustCompile(`^pre-migration-v\d+\.db$`)
	partialName      = regexp.MustCompile(`\.db\.\d+\.partial$`)
)

// BackupDir is where backups go by default.
func BackupDir(dataDir string) string { return filepath.Join(dataDir, "backups") }

// Backup writes a timestamped copy of the database to dir and returns its
// path. keep > 0 deletes all but the newest keep of these copies in dir;
// copies made before migrations are not counted.
func Backup(ctx context.Context, conn *sql.DB, dir string, now time.Time, keep int) (string, error) {
	path := filepath.Join(dir, "ggl-"+now.UTC().Format("20060102T150405Z")+".db")
	if err := Snapshot(ctx, conn, path); err != nil {
		return "", err
	}
	if keep > 0 {
		if err := prune(dir, backupName, keep); err != nil {
			return path, fmt.Errorf("remove old backups: %w", err)
		}
	}
	return path, nil
}

// Snapshot writes a consistent copy of the open database to path, readable by
// the owner only. The server may keep writing meanwhile. path appears only once
// the copy is complete and checked.
func Snapshot(ctx context.Context, conn *sql.DB, path string) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create backup dir: %w", err)
	}
	if err := removeStalePartials(dir); err != nil {
		return fmt.Errorf("remove unfinished backups: %w", err)
	}
	f, err := os.CreateTemp(dir, filepath.Base(path)+".*.partial") // mode 0600
	if err != nil {
		return fmt.Errorf("create backup: %w", err)
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Close(); err != nil {
		return fmt.Errorf("create backup: %w", err)
	}
	// VACUUM INTO accepts an existing empty file and keeps its mode.
	if _, err := conn.ExecContext(ctx, `VACUUM INTO ?`, tmp); err != nil {
		return fmt.Errorf("copy database: %w", err)
	}
	if err := checkCopy(ctx, tmp); err != nil {
		return err
	}
	if err := syncPath(tmp); err != nil {
		return fmt.Errorf("flush backup: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("finish backup: %w", err)
	}
	if err := syncPath(dir); err != nil {
		return fmt.Errorf("flush backup dir: %w", err)
	}
	return nil
}

func checkCopy(ctx context.Context, path string) error {
	// immutable: nobody else writes to it, and no -wal or -shm files appear.
	dsn := (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1"}).String()
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return fmt.Errorf("check backup: %w", err)
	}
	defer conn.Close()
	var result string
	if err := conn.QueryRowContext(ctx, `PRAGMA quick_check(1)`).Scan(&result); err != nil {
		return fmt.Errorf("check backup: %w", err)
	}
	if result != "ok" {
		return errors.New("check backup: the copy is damaged: " + result)
	}
	return nil
}

func syncPath(path string) error {
	f, err := os.Open(path) //nolint:gosec // G304: operator-chosen backup path
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

// prune deletes all but the newest keep files matching name in dir.
func prune(dir string, name *regexp.Regexp, keep int) error {
	files, err := list(dir, name)
	if err != nil {
		return err
	}
	slices.SortFunc(files, func(a, b fs.FileInfo) int {
		return cmp.Or(b.ModTime().Compare(a.ModTime()), strings.Compare(b.Name(), a.Name()))
	})
	for _, f := range files[min(keep, len(files)):] {
		if err := os.Remove(filepath.Join(dir, f.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func removeStalePartials(dir string) error {
	files, err := list(dir, partialName)
	if err != nil {
		return err
	}
	for _, f := range files {
		if time.Since(f.ModTime()) < partialMaxAge {
			continue
		}
		if err := os.Remove(filepath.Join(dir, f.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func list(dir string, name *regexp.Regexp) ([]fs.FileInfo, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []fs.FileInfo
	for _, e := range entries {
		if !e.Type().IsRegular() || !name.MatchString(e.Name()) {
			continue
		}
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, info)
	}
	return out, nil
}
