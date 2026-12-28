// SPDX-License-Identifier: AGPL-3.0-or-later

// Package accounts links, lists and unlinks store accounts.
//
// Link flows are bound to the user who started them: begin creates a
// pending_auth row holding a single-use flow token (only its SHA-256 is
// stored) and the connector's sealed state, and completion must come from the
// same signed-in user within 15 minutes. Credentials are sealed with AAD
// bound to their account row before they touch the database.
package accounts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/crypto"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/stores/steam"
	syncsvc "github.com/GokhanOfficial/GeekGameLibrary/internal/sync"
)

// FlowTTL is how long a started link flow stays valid.
const FlowTTL = 15 * time.Minute

// CallbackPath is the Steam OpenID return path (relative to the base URL).
const CallbackPath = "/api/v1/accounts/link/steam/callback"

// Errors returned to the HTTP layer.
var (
	ErrStoreUnavailable = errors.New("accounts: store not available")
	ErrFlowExpired      = errors.New("accounts: link flow expired or unknown")
	ErrLinkedElsewhere  = errors.New("accounts: store account is linked to another user")
	ErrNotFound         = errors.New("accounts: not found")
	ErrNotSteam         = errors.New("accounts: not a Steam account")
	ErrWrongMode        = errors.New("accounts: wrong link flow type for this endpoint")
)

// Options configures a Service.
type Options struct {
	DB       *sql.DB
	Registry *syncsvc.Registry
	Sync     *syncsvc.Service
	Sealer   *crypto.Sealer
	// BaseURL is the public origin, used to build the Steam return URL.
	BaseURL string
	Log     *slog.Logger
	Now     func() time.Time
}

// Service implements the account operations.
type Service struct {
	db       *sql.DB
	q        *sqlc.Queries
	registry *syncsvc.Registry
	sync     *syncsvc.Service
	sealer   *crypto.Sealer
	baseURL  string
	log      *slog.Logger
	now      func() time.Time
}

// New returns a Service.
func New(o Options) *Service {
	s := &Service{
		db: o.DB, q: sqlc.New(o.DB), registry: o.Registry, sync: o.Sync, sealer: o.Sealer,
		baseURL: strings.TrimRight(o.BaseURL, "/"), log: o.Log, now: o.Now,
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.now == nil {
		s.now = time.Now
	}
	return s
}

// LinkStart is the response of Begin.
type LinkStart struct {
	FlowID    string
	Mode      stores.LinkMode
	URL       string
	PasteHint string
}

// View is a store account as shown to its owner.
type View struct {
	ID                    int64
	Store                 string
	DisplayName           string
	Status                string
	StatusCode            *string
	LastError             *string
	LastSyncAt            *time.Time
	LastSuccessAt         *time.Time
	Syncing               bool
	ItemCount             int64
	ManualSyncAvailableAt *time.Time
	HasOwnAPIKey          bool
}

func (s *Service) pendingAAD(id int64) []byte { return crypto.AAD("pending_auth", id) }

// Begin starts a link flow for the user. A user has at most one open flow per
// store; starting another replaces it.
func (s *Service) Begin(ctx context.Context, userID int64, store stores.Store) (LinkStart, error) {
	conn, ok := s.registry.Connector(store)
	if !ok {
		return LinkStart{}, ErrStoreUnavailable
	}
	token, err := crypto.NewToken()
	if err != nil {
		return LinkStart{}, fmt.Errorf("accounts: flow token: %w", err)
	}
	var start stores.LinkStart
	err = db.InTx(ctx, s.db, func(q *sqlc.Queries) error {
		if err := q.PendingDeleteForUserStore(ctx, sqlc.PendingDeleteForUserStoreParams{UserID: userID, Store: string(store)}); err != nil {
			return err
		}
		now := s.now()
		id, err := q.PendingInsert(ctx, sqlc.PendingInsertParams{
			TokenHash: crypto.HashToken(token), UserID: userID, Store: string(store),
			ExpiresAt: now.Add(FlowTTL).Unix(), CreatedAt: now.Unix(),
		})
		if err != nil {
			return err
		}
		callback := ""
		if s.baseURL != "" {
			callback = s.baseURL + CallbackPath + "?flow=" + url.QueryEscape(token)
		}
		start, err = conn.BeginLink(ctx, stores.BeginLinkRequest{CallbackURL: callback})
		if err != nil {
			return err
		}
		if len(start.PendingState) > 0 {
			sealed, err := s.sealer.Seal(start.PendingState, s.pendingAAD(id))
			if err != nil {
				return err
			}
			return q.PendingSetCiphertext(ctx, sqlc.PendingSetCiphertextParams{Ciphertext: sealed, ID: id})
		}
		return nil
	})
	if err != nil {
		return LinkStart{}, err
	}
	return LinkStart{FlowID: token, Mode: start.Mode, URL: start.URL, PasteHint: start.PasteHint}, nil
}

// lookupFlow returns the user's pending flow for the store.
func (s *Service) lookupFlow(ctx context.Context, q *sqlc.Queries, userID int64, store stores.Store, token string, claim bool) (sqlc.PendingAuth, []byte, error) {
	if !crypto.ValidToken(token) {
		return sqlc.PendingAuth{}, nil, ErrFlowExpired
	}
	var (
		row sqlc.PendingAuth
		err error
	)
	if claim {
		row, err = q.PendingClaimByHash(ctx, crypto.HashToken(token))
	} else {
		row, err = q.PendingGetByHash(ctx, crypto.HashToken(token))
	}
	if errors.Is(err, sql.ErrNoRows) {
		return sqlc.PendingAuth{}, nil, ErrFlowExpired
	}
	if err != nil {
		return sqlc.PendingAuth{}, nil, err
	}
	// Another user's flow, another store's flow and an expired flow all look
	// the same to the caller.
	if row.UserID != userID || row.Store != string(store) || row.ExpiresAt <= s.now().Unix() {
		return sqlc.PendingAuth{}, nil, ErrFlowExpired
	}
	var state []byte
	if len(row.Ciphertext) > 0 {
		state, err = s.sealer.Open(row.Ciphertext, s.pendingAAD(row.ID))
		if err != nil {
			return sqlc.PendingAuth{}, nil, ErrFlowExpired
		}
	}
	return row, state, nil
}

// CompletePaste finishes a paste flow with the value the user copied back. A
// value the store rejects as malformed keeps the flow open so the user can
// retry; every other outcome ends it.
func (s *Service) CompletePaste(ctx context.Context, userID int64, store stores.Store, flowID, input string) (View, error) {
	conn, ok := s.registry.Connector(store)
	if !ok {
		return View{}, ErrStoreUnavailable
	}
	row, state, err := s.lookupFlow(ctx, s.q, userID, store, flowID, false)
	if err != nil {
		return View{}, err
	}
	la, err := conn.CompleteLink(ctx, stores.CompleteLinkRequest{PendingState: state, Input: input})
	if err != nil {
		if !errors.Is(err, stores.ErrInvalidInput) {
			_ = s.q.PendingDelete(ctx, row.ID)
		}
		return View{}, err
	}
	return s.finishLink(ctx, userID, store, la, row.ID)
}

// CompleteSteam finishes the Steam OpenID redirect flow. The flow is
// single-use: it is deleted as soon as it is looked up.
func (s *Service) CompleteSteam(ctx context.Context, userID int64, flowID string, query url.Values) (View, error) {
	conn, ok := s.registry.Connector(stores.Steam)
	if !ok || s.baseURL == "" {
		return View{}, ErrStoreUnavailable
	}
	_, state, err := s.lookupFlow(ctx, s.q, userID, stores.Steam, flowID, true)
	if err != nil {
		return View{}, err
	}
	la, err := conn.CompleteLink(ctx, stores.CompleteLinkRequest{
		PendingState:  state,
		CallbackURL:   s.baseURL + CallbackPath + "?flow=" + url.QueryEscape(flowID),
		CallbackQuery: query,
	})
	if err != nil {
		return View{}, err
	}
	return s.finishLink(ctx, userID, stores.Steam, la, 0)
}

// finishLink stores the linked account. pendingID, when non-zero, is deleted
// in the same transaction.
func (s *Service) finishLink(ctx context.Context, userID int64, store stores.Store, la stores.LinkedAccount, pendingID int64) (View, error) {
	ext := strings.TrimSpace(la.ExternalID)
	if ext == "" || len(ext) > 128 || len(la.Credentials) == 0 {
		return View{}, fmt.Errorf("accounts: connector returned an incomplete account: %w", stores.ErrUpstream)
	}
	name := strings.TrimSpace(la.DisplayName)
	if name == "" {
		name = ext
	}
	if r := []rune(name); len(r) > 100 {
		name = string(r[:100])
	}

	var accountID int64
	err := db.InTx(ctx, s.db, func(q *sqlc.Queries) error {
		now := s.now()
		existing, err := q.AcctGetByExternal(ctx, sqlc.AcctGetByExternalParams{Store: string(store), ExternalID: ext})
		switch {
		case err == nil:
			if existing.UserID != userID {
				return ErrLinkedElsewhere
			}
			accountID = existing.ID
			// Steam credentials hold only the user's own API key, which a
			// re-link must not drop while it can still be read, unless Steam
			// rejected it: the next sync would only fail with it again.
			keep := false
			if store == stores.Steam {
				blob, err := s.steamCredentials(ctx, q, accountID)
				if err != nil {
					return err
				}
				keep = blob != nil && existing.StatusCode.String != syncsvc.CodeNeedsReauth
			}
			if !keep {
				if err := s.sync.PersistCredentials(ctx, q, accountID, la.Credentials, la.CredentialsExpireAt); err != nil {
					return err
				}
			}
			if err := q.AcctRelink(ctx, sqlc.AcctRelinkParams{DisplayName: name, NextSyncAt: now.Unix(), ID: accountID}); err != nil {
				return err
			}
		case errors.Is(err, sql.ErrNoRows):
			accountID, err = q.AcctInsert(ctx, sqlc.AcctInsertParams{
				UserID: userID, Store: string(store), ExternalID: ext, DisplayName: name,
				NextSyncAt: now.Unix(), CreatedAt: now.Unix(),
			})
			if err != nil {
				if db.IsUnique(err) {
					return ErrLinkedElsewhere
				}
				return err
			}
			sealed, err := s.sync.SealCredentials(accountID, la.Credentials)
			if err != nil {
				return err
			}
			var exp sql.NullInt64
			if !la.CredentialsExpireAt.IsZero() {
				exp = sql.NullInt64{Int64: la.CredentialsExpireAt.Unix(), Valid: true}
			}
			if err := q.CredInsert(ctx, sqlc.CredInsertParams{
				AccountID: accountID, Ciphertext: sealed, KeyVersion: int64(s.sealer.Version()),
				ExpiresAt: exp, UpdatedAt: now.Unix(),
			}); err != nil {
				return err
			}
		default:
			return err
		}
		if pendingID != 0 {
			return q.PendingDelete(ctx, pendingID)
		}
		return nil
	})
	if err != nil {
		return View{}, err
	}
	s.sync.NotifyCredentialsChanged(accountID)
	return s.view(ctx, userID, accountID)
}

// List returns the user's accounts.
func (s *Service) List(ctx context.Context, userID int64) ([]View, error) {
	rows, err := s.q.AcctListByUser(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("accounts: list: %w", err)
	}
	out := make([]View, 0, len(rows))
	for _, r := range rows {
		out = append(out, s.toView(ctx, r))
	}
	return out, nil
}

func (s *Service) view(ctx context.Context, userID, id int64) (View, error) {
	r, err := s.q.AcctGetForUser(ctx, sqlc.AcctGetForUserParams{ID: id, UserID: userID})
	if errors.Is(err, sql.ErrNoRows) {
		return View{}, ErrNotFound
	}
	if err != nil {
		return View{}, err
	}
	return s.toView(ctx, r), nil
}

func (s *Service) toView(ctx context.Context, r sqlc.StoreAccount) View {
	v := View{
		ID: r.ID, Store: r.Store, DisplayName: r.DisplayName, Status: r.Status,
		Syncing: s.sync.IsSyncing(r.ID), ItemCount: r.ItemCount,
	}
	if r.StatusCode.Valid {
		v.StatusCode = &r.StatusCode.String
	}
	if r.LastError.Valid {
		v.LastError = &r.LastError.String
	}
	v.LastSyncAt = unixPtr(r.LastSyncAt)
	v.LastSuccessAt = unixPtr(r.LastSuccessAt)
	if r.ManualSyncAfter.Valid && r.ManualSyncAfter.Int64 > s.now().Unix() {
		v.ManualSyncAvailableAt = unixPtr(r.ManualSyncAfter)
	}
	if r.Store == string(stores.Steam) {
		v.HasOwnAPIKey = s.hasOwnKey(ctx, r.ID)
	}
	return v
}

func unixPtr(n sql.NullInt64) *time.Time {
	if !n.Valid {
		return nil
	}
	t := time.Unix(n.Int64, 0).UTC()
	return &t
}

// hasOwnKey reports whether a Steam account's sealed credentials carry the
// user's own Web API key. The blob is the Steam connector's JSON document;
// steam.WithAPIKey writes the "api_key" field this reads (see the test that
// keeps the two in sync).
func (s *Service) hasOwnKey(ctx context.Context, accountID int64) bool {
	blob, err := s.sync.OpenCredentials(ctx, s.q, accountID)
	if err != nil {
		return false
	}
	var c struct {
		APIKey string `json:"api_key"`
	}
	return json.Unmarshal(blob, &c) == nil && c.APIKey != ""
}

// Delete unlinks an account: the connector is told to forget the device where
// it supports that (best effort), then the account row goes, and with it the
// credentials and ownerships.
func (s *Service) Delete(ctx context.Context, userID, id int64) error {
	acct, err := s.q.AcctGetForUser(ctx, sqlc.AcctGetForUserParams{ID: id, UserID: userID})
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("accounts: load: %w", err)
	}
	if conn, ok := s.registry.Connector(stores.Store(acct.Store)); ok {
		if u, ok := conn.(stores.Unlinker); ok {
			s.unlink(ctx, u, acct)
		}
	}
	return db.InTx(ctx, s.db, func(q *sqlc.Queries) error {
		if _, err := q.AcctDelete(ctx, sqlc.AcctDeleteParams{ID: id, UserID: userID}); err != nil {
			return err
		}
		if _, err := q.SyncDeleteOrphanProducts(ctx); err != nil {
			return err
		}
		_, err := q.SyncDeleteOrphanGames(ctx)
		return err
	})
}

// UnlinkAllForUser tells every connector that supports it to forget the
// user's accounts (best effort: failures are logged and skipped). It removes
// nothing itself. The admin user-deletion path calls it before the cascade
// deletes the credentials it needs.
func (s *Service) UnlinkAllForUser(ctx context.Context, userID int64) {
	accts, err := s.q.AcctListByUser(ctx, userID)
	if err != nil {
		s.log.WarnContext(ctx, "accounts: cannot list accounts to unlink", "user", userID, "err", err)
		return
	}
	for _, acct := range accts {
		if conn, ok := s.registry.Connector(stores.Store(acct.Store)); ok {
			if u, ok := conn.(stores.Unlinker); ok {
				s.unlink(ctx, u, acct)
			}
		}
	}
}

func (s *Service) unlink(ctx context.Context, u stores.Unlinker, acct sqlc.StoreAccount) {
	creds, err := s.sync.OpenCredentials(ctx, s.q, acct.ID)
	if err != nil {
		s.log.WarnContext(ctx, "accounts: cannot open credentials to unlink", "account", acct.ID, "store", acct.Store)
		return
	}
	uctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := u.Unlink(uctx, creds); err != nil {
		s.log.WarnContext(ctx, "accounts: store unlink failed; continuing", "account", acct.ID, "store", acct.Store, "err", err)
	}
}

// SetSteamKey validates and stores the account's own Steam Web API key.
// Validation errors are the steam package's (ErrInvalidAPIKey,
// ErrKeyCannotReadLibrary) or stores.ErrRateLimited / upstream errors.
func (s *Service) SetSteamKey(ctx context.Context, userID, id int64, key string) error {
	acct, sc, err := s.steamAccount(ctx, userID, id)
	if err != nil {
		return err
	}
	key = strings.TrimSpace(key)
	vctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := sc.ValidateAPIKey(vctx, key, acct.ExternalID); err != nil {
		return err
	}
	return s.rewriteSteamKey(ctx, acct, key)
}

// ClearSteamKey removes the account's own API key.
func (s *Service) ClearSteamKey(ctx context.Context, userID, id int64) error {
	acct, _, err := s.steamAccount(ctx, userID, id)
	if err != nil {
		return err
	}
	return s.rewriteSteamKey(ctx, acct, "")
}

func (s *Service) steamAccount(ctx context.Context, userID, id int64) (sqlc.StoreAccount, *steam.Connector, error) {
	acct, err := s.q.AcctGetForUser(ctx, sqlc.AcctGetForUserParams{ID: id, UserID: userID})
	if errors.Is(err, sql.ErrNoRows) {
		return sqlc.StoreAccount{}, nil, ErrNotFound
	}
	if err != nil {
		return sqlc.StoreAccount{}, nil, err
	}
	if acct.Store != string(stores.Steam) {
		return sqlc.StoreAccount{}, nil, ErrNotSteam
	}
	sc := s.registry.Steam()
	if sc == nil {
		return sqlc.StoreAccount{}, nil, ErrStoreUnavailable
	}
	return acct, sc, nil
}

// steamCredentials returns a Steam account's stored credentials, or nil when
// they can no longer be read (another master key, damaged data). At worst that
// loses the user's own API key, so callers may start over.
func (s *Service) steamCredentials(ctx context.Context, q *sqlc.Queries, id int64) ([]byte, error) {
	blob, err := s.sync.OpenCredentials(ctx, q, id)
	if err == nil {
		_, err = steam.WithAPIKey(blob, "")
	}
	switch {
	case err == nil:
		return blob, nil
	case errors.Is(err, crypto.ErrDecrypt), errors.Is(err, stores.ErrNeedsReauth): // the latter: not a credentials document
		s.log.WarnContext(ctx, "accounts: replacing unreadable Steam credentials", "account", id)
		return nil, nil
	}
	return nil, fmt.Errorf("accounts: open credentials: %w", err)
}

// rewriteSteamKey stores the key (or removes it when empty) and clears the
// account's failure state in one transaction, then syncs right away: the change
// may fix a rejected key or a private-profile warning.
func (s *Service) rewriteSteamKey(ctx context.Context, acct sqlc.StoreAccount, key string) error {
	err := db.InTx(ctx, s.db, func(q *sqlc.Queries) error {
		blob, err := s.steamCredentials(ctx, q, acct.ID)
		if err != nil {
			return err
		}
		blob, err = steam.WithAPIKey(blob, key)
		if err != nil {
			return err
		}
		if err := s.sync.PersistCredentials(ctx, q, acct.ID, blob, time.Time{}); err != nil {
			return fmt.Errorf("accounts: store credentials: %w", err)
		}
		if err := q.AcctScheduleNow(ctx, sqlc.AcctScheduleNowParams{NextSyncAt: s.now().Unix(), ID: acct.ID}); err != nil {
			return fmt.Errorf("accounts: schedule sync: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.sync.NotifyCredentialsChanged(acct.ID)
	return nil
}

// AdminAccount is one row of the admin sync overview.
type AdminAccount struct {
	ID            int64
	UserID        int64
	Username      string
	UserName      string
	Store         string
	DisplayName   string
	Status        string
	StatusCode    *string
	LastError     *string
	LastSyncAt    *time.Time
	LastSuccessAt *time.Time
	NextSyncAt    time.Time
	ItemCount     int64
	Syncing       bool
}

// AdminOverview lists every account for the sync overview.
func (s *Service) AdminOverview(ctx context.Context) ([]AdminAccount, error) {
	rows, err := s.q.AcctAdminList(ctx)
	if err != nil {
		return nil, fmt.Errorf("accounts: admin list: %w", err)
	}
	out := make([]AdminAccount, 0, len(rows))
	for _, r := range rows {
		a := AdminAccount{
			ID: r.ID, UserID: r.UserID, Username: r.Username, UserName: r.UserDisplayName, Store: r.Store,
			DisplayName: r.DisplayName, Status: r.Status, ItemCount: r.ItemCount,
			LastSyncAt: unixPtr(r.LastSyncAt), LastSuccessAt: unixPtr(r.LastSuccessAt),
			NextSyncAt: time.Unix(r.NextSyncAt, 0).UTC(), Syncing: s.sync.IsSyncing(r.ID),
		}
		if r.StatusCode.Valid {
			a.StatusCode = &r.StatusCode.String
		}
		if r.LastError.Valid {
			a.LastError = &r.LastError.String
		}
		out = append(out, a)
	}
	return out, nil
}
