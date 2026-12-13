// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/devseed"
)

type pageBody struct {
	Games         []map[string]any `json:"games"`
	Total         int              `json:"total"`
	FilteredTotal int              `json:"filteredTotal"`
	ObscureCount  int              `json:"obscureCount"`
	Offset        int              `json:"offset"`
	Limit         int              `json:"limit"`
	HasMore       bool             `json:"hasMore"`
	NextOffset    *int             `json:"nextOffset"`
	PresentStores []string         `json:"presentStores"`
	Counts        map[string]int   `json:"counts"`
}

func TestLibraryPageEndpoint(t *testing.T) {
	e := newStoreEnv(t)
	res, err := devseed.Seed(context.Background(), e.db, devseed.Options{Users: 3, Games: 300, Seed: 7, BaseUserID: e.adminID, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`UPDATE games SET igdb_id = 100000 + id, igdb_rating_count = 0 WHERE id % 3 = 0`); err != nil {
		t.Fatal(err)
	}
	c := e.admin
	base := fmt.Sprintf("/api/v1/libraries/group-%d/games", res.GroupID)
	get := func(query string) pageBody {
		t.Helper()
		st, _, raw := c.raw("GET", base+query, nil)
		var p pageBody
		if err := json.Unmarshal(raw, &p); st != 200 || err != nil {
			t.Fatalf("%s: %d %v %s", query, st, err, raw)
		}
		return p
	}

	p := get("")
	if p.Limit != 60 || p.Offset != 0 || len(p.Games) != 60 || !p.HasMore || p.NextOffset == nil || *p.NextOffset != 60 ||
		p.Total != p.FilteredTotal || p.Counts["all"] != p.Total || len(p.PresentStores) == 0 || p.ObscureCount == 0 {
		t.Fatalf("page 1: %+v", p)
	}
	if got := get("?limit=9999"); got.Limit != 200 || len(got.Games) != 200 {
		t.Errorf("limit not clamped: %d", got.Limit)
	}
	if got := get("?limit=0"); got.Limit != 1 || len(got.Games) != 1 {
		t.Errorf("limit not clamped up: %d", got.Limit)
	}
	if got := get("?offset=100000"); got.Games == nil || len(got.Games) != 0 || got.HasMore || got.NextOffset != nil {
		t.Errorf("out of range: %+v", got)
	}
	got := get("?own=mine&stores=steam,,gog&owners=" + fmt.Sprint(e.adminID) + ",&sort=recent&hideObscure=1&locale=tr&q=%C4%B0")
	if got.Total != p.Total-p.ObscureCount || got.FilteredTotal >= got.Total {
		t.Errorf("filtered: %+v", got)
	}
	if off := get("?hideObscure=0"); off.Total != p.Total {
		t.Errorf("hideObscure=0: %d", off.Total)
	}

	st, h, plain := c.raw("GET", base, nil)
	etag := h.Get("ETag")
	if st != 200 || !strings.HasPrefix(etag, `W/"`) || h.Get("Cache-Control") != "private, no-cache" || !strings.Contains(h.Get("Vary"), "Cookie") {
		t.Fatalf("headers %d %v", st, h)
	}
	if st, h2, b := c.raw("GET", base, nil, "If-None-Match", etag); st != 304 || len(b) != 0 || h2.Get("ETag") != etag {
		t.Errorf("revalidation: %d %d bytes", st, len(b))
	}
	if st, _, _ := c.raw("GET", base+"?offset=60", nil, "If-None-Match", etag); st != 200 {
		t.Errorf("another page must not match page 1's ETag: %d", st)
	}
	st, hz, zraw := c.raw("GET", base, nil, "Accept-Encoding", "gzip")
	if st != 200 || hz.Get("Content-Encoding") != "gzip" {
		t.Fatalf("gzip: %d %q", st, hz.Get("Content-Encoding"))
	}
	zr, err := gzip.NewReader(strings.NewReader(string(zraw)))
	if err != nil {
		t.Fatal(err)
	}
	if body, err := io.ReadAll(zr); err != nil || string(body) != string(plain) {
		t.Errorf("gzip body differs: %v", err)
	}

	for _, q := range []string{"limit=x", "offset=-1", "offset=1.5", "own=theirs", "sort=size", "locale=de", "stores=steam,uplay", "owners=a", "owners=0", "hideObscure=yes"} {
		if st, body, _ := c.call("GET", base+"?"+q, nil); st != 400 || errCode(body) != "invalid_query" {
			t.Errorf("%s: %d %v, want 400", q, st, body)
		}
	}
	for _, path := range []string{"/api/v1/libraries/group-999/games", "/api/v1/libraries/nonsense/games", "/api/v1/libraries/group-0/games?limit=x"} {
		if st, body, _ := c.call("GET", path, nil); st != 404 || errCode(body) != "not_found" {
			t.Errorf("%s: %d %v, want 404", path, st, body)
		}
	}
	if st, body, _ := e.bob.call("GET", base, nil); st != 404 || errCode(body) != "not_found" {
		t.Errorf("non-member: %d %v", st, body)
	}
	if st, _, _ := newClient(t, e.srv).call("GET", base, nil); st != 401 {
		t.Errorf("anonymous: %d", st)
	}
	if st, _, _ := c.call("GET", "/api/v1/libraries/me/games", nil); st != 200 {
		t.Errorf("personal: %d", st)
	}

	recent := fmt.Sprintf("/api/v1/libraries/group-%d/recent", res.GroupID)
	if st, list := c.list(recent + "?hideObscure=true"); st != 200 {
		t.Errorf("recent: %d", st)
	} else {
		for _, a := range list {
			if int64(a["gameId"].(float64))%3 == 0 {
				_, d, _ := c.call("GET", fmt.Sprintf("/api/v1/games/%.0f?scope=group-%d", a["gameId"], res.GroupID), nil)
				if d["obscure"] == true {
					t.Errorf("obscure game in filtered recent: %v", a)
				}
			}
		}
	}
	if st, body, _ := c.call("GET", recent+"?hideObscure=maybe", nil); st != 400 || errCode(body) != "invalid_query" {
		t.Errorf("recent bad flag: %d %v", st, body)
	}
}

func TestPageQueryDistinctFilters(t *testing.T) {
	v := url.Values{"owners": {"1,01,2,1"}, "stores": {strings.Repeat("steam,", 100) + "gog"}}
	q, bad := parsePageQuery(v)
	if bad != "" || len(q.Owners) != 2 || len(q.Stores) != 2 {
		t.Fatalf("owners=%v stores=%d bad=%q", q.Owners, len(q.Stores), bad)
	}
	var ids []string
	for i := 1; i <= 51; i++ {
		ids = append(ids, fmt.Sprint(i))
	}
	v.Set("owners", strings.Join(ids, ","))
	if _, bad := parsePageQuery(v); bad != "owners" {
		t.Fatal("accepted 51 owners")
	}
}
