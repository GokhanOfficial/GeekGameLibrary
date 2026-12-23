// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"database/sql"
	"fmt"
	"io"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/config"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/devseed"
)

// devSeed is the hidden "ggl dev-seed" subcommand. It fills the configured
// database with synthetic users, a group and games so the library endpoints
// can be tried by hand. It does nothing unless GGL_DEV_SEED=1, so production
// containers cannot be seeded by accident, and it is not listed in the usage
// text.
func devSeed(getenv func(string) string, stdout, stderr io.Writer) int {
	if getenv("GGL_DEV_SEED") != "1" {
		fmt.Fprintln(stderr, "ggl: dev-seed is disabled; set GGL_DEV_SEED=1 to enable it (development only)")
		return 2
	}
	cfg, err := config.Load(getenv, config.Options{})
	if err != nil {
		fmt.Fprintf(stderr, "ggl dev-seed: %v\n", err)
		return 1
	}
	ctx := context.Background()
	conn, err := db.Open(ctx, cfg.DataDir)
	if err != nil {
		fmt.Fprintf(stderr, "ggl dev-seed: %v\n", err)
		return 1
	}
	defer conn.Close()
	if _, _, err := db.Upgrade(ctx, conn, cfg.DataDir); err != nil {
		fmt.Fprintf(stderr, "ggl dev-seed: %v\n", err)
		return 1
	}
	// The first existing user (whoever signed in first) joins the data.
	var base int64
	err = conn.QueryRowContext(ctx, `SELECT id FROM users ORDER BY id LIMIT 1`).Scan(&base)
	if err != nil && err != sql.ErrNoRows { //nolint:errorlint // sentinel
		fmt.Fprintf(stderr, "ggl dev-seed: %v\n", err)
		return 1
	}
	res, err := devseed.Seed(ctx, conn, devseed.Options{Users: 4, Games: 3000, OwnedFraction: 0.5, BaseUserID: base, Seed: 1})
	if err != nil {
		fmt.Fprintf(stderr, "ggl dev-seed: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "seeded group %d: %d users, %d games, %d ownerships\n", res.GroupID, len(res.UserIDs), len(res.GameIDs), res.Ownerships)
	return 0
}
