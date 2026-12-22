// SPDX-License-Identifier: AGPL-3.0-or-later

// Package devseed fills a database with generated users, a group, store
// accounts, games and ownerships for tests and local development. It is not
// used by any production path: the only caller outside tests is the
// "ggl dev-seed" subcommand, which refuses to run unless GGL_DEV_SEED=1.
//
// All data is synthetic: placeholder titles, example.com-style image hosts
// and users that cannot sign in (no Kratos identity is linked to them).
package devseed

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"time"
)

// Options controls the generated dataset.
type Options struct {
	// Users is how many users take part, including BaseUserID.
	Users int
	// Games is the size of the shared catalog.
	Games int
	// OwnedFraction is the chance (0..1) that a user owns a catalog game.
	OwnedFraction float64
	// BaseUserID, when set, is an existing user to use as the first
	// participant (and group owner); otherwise a user is generated.
	BaseUserID int64
	// Seed makes the dataset reproducible.
	Seed uint64
	// GroupName names the group all users join.
	GroupName string
	// Now is the reference time for playtimes.
	Now time.Time
}

// Result lists what was created.
type Result struct {
	UserIDs    []int64
	GroupID    int64
	GameIDs    []int64
	Ownerships int
}

// Seed inserts the dataset in one transaction.
func Seed(ctx context.Context, db *sql.DB, o Options) (Result, error) {
	if o.Users < 1 {
		o.Users = 4
	}
	if o.Games < 1 {
		o.Games = 3000
	}
	if o.OwnedFraction <= 0 || o.OwnedFraction > 1 {
		o.OwnedFraction = 0.5
	}
	if o.GroupName == "" {
		o.GroupName = "Seed group"
	}
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	now := o.Now.Unix()
	rng := rand.New(rand.NewPCG(o.Seed, o.Seed^0x9e3779b97f4a7c15)) //nolint:gosec // G404: synthetic data

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var res Result
	suffix := fmt.Sprintf("%x", rng.Uint32())
	for i := range o.Users {
		if i == 0 && o.BaseUserID != 0 {
			res.UserIDs = append(res.UserIDs, o.BaseUserID)
			continue
		}
		r, err := tx.ExecContext(ctx, `INSERT INTO users (username, display_name, avatar_hue, created_at)
			VALUES (?, ?, ?, ?)`, fmt.Sprintf("seed-%s-%d", suffix, i), fmt.Sprintf("Seed User %d", i+1), (i*67)%360, now)
		if err != nil {
			return Result{}, fmt.Errorf("devseed: user: %w", err)
		}
		id, _ := r.LastInsertId()
		res.UserIDs = append(res.UserIDs, id)
	}

	r, err := tx.ExecContext(ctx, `INSERT INTO groups (name, created_by, created_at) VALUES (?, ?, ?)`, o.GroupName, res.UserIDs[0], now)
	if err != nil {
		return Result{}, fmt.Errorf("devseed: group: %w", err)
	}
	res.GroupID, _ = r.LastInsertId()
	for i, uid := range res.UserIDs {
		role := "member"
		if i == 0 {
			role = "owner"
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO group_members (group_id, user_id, role, joined_at) VALUES (?, ?, ?, ?)`, res.GroupID, uid, role, now); err != nil {
			return Result{}, fmt.Errorf("devseed: member: %w", err)
		}
	}

	genres := []string{"Action", "Adventure", "RPG", "Strategy", "Puzzle", "Simulation", "Indie", "Racing"}
	for g := range o.Games {
		title := fmt.Sprintf("Seed Game %05d", g)
		gj := fmt.Sprintf(`["%s","%s"]`, genres[rng.IntN(len(genres))], genres[rng.IntN(len(genres))])
		r, err := tx.ExecContext(ctx, `INSERT INTO games (title, sort_title, normalized_title, genres, release_date, cover_url, hero_url, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, title, title, fmt.Sprintf("seed game %05d", g), gj,
			fmt.Sprintf("%d-01-01", 1998+rng.IntN(27)),
			fmt.Sprintf("https://images.igdb.com/igdb/image/upload/t_cover_big/seed%05d.jpg", g),
			fmt.Sprintf("https://images.igdb.com/igdb/image/upload/t_1080p/seed%05d.jpg", g), now)
		if err != nil {
			return Result{}, fmt.Errorf("devseed: game: %w", err)
		}
		id, _ := r.LastInsertId()
		res.GameIDs = append(res.GameIDs, id)
	}

	type storeSpec struct{ name, launch string }
	specs := []storeSpec{{"steam", "steam://rungameid/%d"}, {"gog", "goggalaxy://openGameView/%d"}}
	// One account per user and store.
	accounts := make([][]int64, len(res.UserIDs))
	for i, uid := range res.UserIDs {
		for _, sp := range specs {
			r, err := tx.ExecContext(ctx, `INSERT INTO store_accounts (user_id, store, external_id, display_name, status, last_sync_at, last_success_at, next_sync_at, item_count, created_at)
				VALUES (?, ?, ?, ?, 'ok', ?, ?, ?, 0, ?)`, uid, sp.name, fmt.Sprintf("seed-%s-%s-%d", suffix, sp.name, i),
				fmt.Sprintf("%s account %d", sp.name, i+1), now, now, now+43200, now)
			if err != nil {
				return Result{}, fmt.Errorf("devseed: account: %w", err)
			}
			id, _ := r.LastInsertId()
			if _, err := tx.ExecContext(ctx, `INSERT INTO store_credentials (account_id, ciphertext, key_version, updated_at) VALUES (?, x'00', 1, ?)`, id, now); err != nil {
				return Result{}, fmt.Errorf("devseed: credentials: %w", err)
			}
			accounts[i] = append(accounts[i], id)
		}
	}

	// Products are created per (store, game) on first use.
	products := map[[2]int]int64{}
	product := func(si, g int) (int64, error) {
		k := [2]int{si, g}
		if id, ok := products[k]; ok {
			return id, nil
		}
		sp := specs[si]
		r, err := tx.ExecContext(ctx, `INSERT INTO store_products (store, store_product_id, title, game_id, match_source, matched_at, launch_ref, store_url, created_at, updated_at)
			VALUES (?, ?, ?, ?, 'title', ?, ?, ?, ?, ?)`, sp.name, fmt.Sprint(100000+g), fmt.Sprintf("Seed Game %05d", g), res.GameIDs[g], now,
			fmt.Sprintf(sp.launch, 100000+g), fmt.Sprintf("https://store.example.com/%s/%d", sp.name, 100000+g), now, now)
		if err != nil {
			return 0, err
		}
		id, _ := r.LastInsertId()
		products[k] = id
		return id, nil
	}

	counts := map[int64]int{}
	for i := range res.UserIDs {
		for g := range o.Games {
			if rng.Float64() >= o.OwnedFraction {
				continue
			}
			// Mostly one store, sometimes both.
			chosen := []int{rng.IntN(len(specs))}
			if rng.IntN(10) == 0 {
				chosen = []int{0, 1}
			}
			for _, si := range chosen {
				pid, err := product(si, g)
				if err != nil {
					return Result{}, fmt.Errorf("devseed: product: %w", err)
				}
				var play, last any
				if rng.IntN(3) == 0 {
					play = rng.IntN(5000)
					if rng.IntN(4) == 0 {
						last = now - int64(rng.IntN(365*24*3600))
					}
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO ownerships (account_id, product_id, playtime_minutes, last_played_at, first_seen_at, last_seen_at)
					VALUES (?, ?, ?, ?, ?, ?)`, accounts[i][si], pid, play, last, now, now); err != nil {
					return Result{}, fmt.Errorf("devseed: ownership: %w", err)
				}
				counts[accounts[i][si]]++
				res.Ownerships++
			}
		}
	}
	for id, n := range counts {
		if _, err := tx.ExecContext(ctx, `UPDATE store_accounts SET item_count = ? WHERE id = ?`, n, id); err != nil {
			return Result{}, err
		}
	}
	return res, tx.Commit()
}
