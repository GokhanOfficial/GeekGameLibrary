// SPDX-License-Identifier: AGPL-3.0-or-later

package library

import (
	"context"
	"database/sql"
	"slices"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
)

// VisibleOwner is the public identity of a visible owner in a library scope.
type VisibleOwner struct {
	UserID      int64  `json:"userId"`
	DisplayName string `json:"displayName"`
	AvatarHue   int64  `json:"avatarHue"`
}

// Ownership reports the viewer's ownership and the scope's visible owners.
// A viewer who hid a game still owns it.
type Ownership struct {
	OwnedByMe bool
	Owners    []VisibleOwner
}

// OwnershipByGame checks scope access and loads ownership for the requested
// games using the same rows and aggregation as the library.
func (s *Service) OwnershipByGame(ctx context.Context, userID int64, sc Scope, gameIDs map[int64]struct{}) (map[int64]Ownership, error) {
	out := make(map[int64]Ownership, len(gameIDs))
	d, err := s.loadScopeMeta(ctx, userID, sc)
	if err != nil {
		return nil, err
	}
	ids := make([]sql.NullInt64, 0, len(gameIDs))
	for id := range gameIDs {
		ids = append(ids, sql.NullInt64{Int64: id, Valid: true})
	}
	visible := map[[2]int64]bool{}
	add := func(id, user int64, hidden bool) {
		if user == userID {
			out[id] = Ownership{OwnedByMe: true}
		}
		if !hidden {
			visible[[2]int64{id, user}] = true
		}
	}
	for batch := range slices.Chunk(ids, gameBatchSize) {
		if sc.Group {
			rows, err := s.q.LibGroupOwnershipByGames(ctx, sqlc.LibGroupOwnershipByGamesParams{GroupID: sc.GroupID, GameIds: batch})
			if err != nil {
				return nil, err
			}
			for _, r := range rows {
				add(r.GameID.Int64, r.UserID, r.Hidden != 0)
			}
		} else {
			rows, err := s.q.LibPersonalOwnershipByGames(ctx, sqlc.LibPersonalOwnershipByGamesParams{UserID: userID, GameIds: batch})
			if err != nil {
				return nil, err
			}
			for _, r := range rows {
				add(r.GameID.Int64, r.UserID, false)
			}
		}
	}
	for id := range gameIDs {
		own := out[id]
		for _, m := range d.members {
			if visible[[2]int64{id, m.ID}] {
				own.Owners = append(own.Owners, VisibleOwner{UserID: m.ID, DisplayName: m.DisplayName, AvatarHue: m.AvatarHue})
			}
		}
		if own.OwnedByMe || len(own.Owners) > 0 {
			out[id] = own
		}
	}
	return out, nil
}
