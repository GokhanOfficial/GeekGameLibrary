// SPDX-License-Identifier: AGPL-3.0-or-later

package giveaways

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"modernc.org/sqlite"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/devseed"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/imgproxy"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/library"
)

type countingConnector struct {
	driver.Connector
	queries int
}
type countingConn struct {
	driver.Conn
	driver.ConnBeginTx
	counter *countingConnector
}

func (c *countingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &countingConn{conn, conn.(driver.ConnBeginTx), c}, nil
}
func (c *countingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.counter.queries++
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func BenchmarkGiveawaysList(b *testing.B) {
	ctx := b.Context()
	dir := b.TempDir()
	setup, err := db.Open(ctx, dir)
	if err != nil {
		b.Fatal(err)
	}
	defer setup.Close()
	if _, err := db.Migrate(ctx, setup); err != nil {
		b.Fatal(err)
	}
	now := time.Unix(1800000000, 0)
	res, err := devseed.Seed(ctx, setup, devseed.Options{Users: 4, Games: 3000, Seed: 42, Now: now})
	if err != nil {
		b.Fatal(err)
	}
	connector, err := sqlite.NewConnector(filepath.Join(dir, db.FileName))
	if err != nil {
		b.Fatal(err)
	}
	counter := &countingConnector{Connector: connector}
	conn := sql.OpenDB(counter)
	defer conn.Close()
	signer := imgproxy.NewSigner(bytes.Repeat([]byte{1}, 32))
	svc := New(Options{DB: conn, Library: library.New(conn, signer, nil), Signer: signer, Sources: []Source{Epic(true)}, Now: func() time.Time { return now }})
	var items []Item
	for i := range 40 {
		title := fmt.Sprintf("Unknown %d", i)
		if i < 15 {
			title = fmt.Sprintf("Seed Game %05d", i)
		}
		items = append(items, Item{Title: title, ExternalID: fmt.Sprint(i), URL: "https://example.com/claim", RedeemStore: "epic", Published: now, Games: []ItemGame{{Title: title, IDs: productIDs{"epic": {fmt.Sprintf("example:%d", i)}}}}})
	}
	if err := svc.apply(ctx, sourceEpic, Snapshot{Items: items}, time.Time{}, now); err != nil {
		b.Fatal(err)
	}
	if _, err := setup.Exec("UPDATE giveaway_games SET game_id=NULL"); err != nil {
		b.Fatal(err)
	}
	counter.queries = 0
	b.ReportAllocs()
	for b.Loop() {
		out, err := svc.List(ctx, res.UserIDs[0], library.Scope{Group: true, GroupID: res.GroupID}, false)
		if err != nil || len(out.Giveaways) != len(items) || out.Giveaways[0].Games[0].GameID == nil {
			b.Fatalf("list: %v", err)
		}
	}
	b.ReportMetric(float64(counter.queries)/float64(b.N), "queries/op")
}
