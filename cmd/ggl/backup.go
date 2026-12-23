// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/config"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db"
)

// backup writes a copy of the database. It works next to a running server and
// changes nothing in the database: pending migrations stay pending.
func backup(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("ggl backup", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dir := flags.String("dir", "", "target `directory` (default: backups in the data directory)")
	keep := flags.Int("keep", 0, "delete all but the newest `count` backups made by this command (0 keeps all)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() > 0 || *keep < 0 {
		fmt.Fprintln(stderr, "Usage: ggl backup [--dir <directory>] [--keep <count>]")
		return 2
	}
	cfg, err := config.Load(getenv, config.Options{})
	if err != nil {
		fmt.Fprintf(stderr, "ggl backup: configuration error: %v\n", err)
		return 1
	}
	if *dir == "" {
		*dir = db.BackupDir(cfg.DataDir)
	}
	// Opening a missing database would create an empty one.
	if _, err := os.Stat(filepath.Join(cfg.DataDir, db.FileName)); err != nil {
		fmt.Fprintf(stderr, "ggl backup: no database: %v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	conn, err := db.Open(ctx, cfg.DataDir)
	if err != nil {
		fmt.Fprintf(stderr, "ggl backup: %v\n", err)
		return 1
	}
	defer conn.Close()
	path, err := db.Backup(ctx, conn, *dir, time.Now(), *keep)
	if path != "" {
		fmt.Fprintln(stdout, path)
	}
	if err != nil {
		fmt.Fprintf(stderr, "ggl backup: %v\n", err)
		return 1
	}
	return 0
}
