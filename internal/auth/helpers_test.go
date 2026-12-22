// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"bytes"
	"context"
	"database/sql"
	"testing"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/sqlc"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/kratos/kratostest"
)

var testCSRFKey = bytes.Repeat([]byte{7}, 32)

func openDB(t *testing.T) *sql.DB {
	t.Helper()
	ctx := context.Background()
	conn, err := db.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := db.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	return conn
}

type fixture struct {
	db       *sql.DB
	q        *sqlc.Queries
	clock    *fakeClock
	kratos   *kratostest.Server
	sessions *Sessions
	svc      *Service
}

func newFixture(t *testing.T) *fixture { return newFixtureWithAdmins(t, AdminPolicy{}) }

func newFixtureWithAdmins(t *testing.T, admins AdminPolicy) *fixture {
	t.Helper()
	f := &fixture{db: openDB(t), clock: newClock(), kratos: kratostest.New(t)}
	f.q = sqlc.New(f.db)
	f.svc = NewService(ServiceDeps{DB: f.db, Admins: admins, Now: f.clock.Now})
	f.sessions = NewSessions(f.svc, kratos.NewValidator(kratos.NewClient(f.kratos.URL, nil), 0, nil), testCSRFKey, SessionOptions{})
	return f
}

// addUser inserts a user without a Kratos identity, as the versions before
// Kratos left them, and returns its id.
func (f *fixture) addUser(t *testing.T, username, role string) int64 {
	t.Helper()
	id, err := f.q.CreateUser(context.Background(), sqlc.CreateUserParams{Username: username, DisplayName: username, Role: role, CreatedAt: 1})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// addLegacyUser is addUser plus the identity row of the former OIDC sign-in.
func (f *fixture) addLegacyUser(t *testing.T, username, role, subject, email string) int64 {
	t.Helper()
	id := f.addUser(t, username, role)
	if _, err := f.db.Exec(`INSERT INTO user_oidc_identities (user_id, issuer, subject, email, created_at) VALUES (?, 'https://idp.example.com', ?, ?, 1)`, id, subject, email); err != nil {
		t.Fatal(err)
	}
	return id
}
