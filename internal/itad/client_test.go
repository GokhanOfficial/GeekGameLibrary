// SPDX-License-Identifier: AGPL-3.0-or-later

package itad

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestGiveawaysPagination(t *testing.T) {
	for _, full := range []bool{false, true} {
		t.Run(strconv.FormatBool(full), func(t *testing.T) {
			var calls atomic.Int32
			key := rand.Text()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				page := int(calls.Add(1)) - 1
				q := r.URL.Query()
				if r.URL.Path != "/giveaways/v1" || r.Header.Get("ITAD-API-Key") != key || q.Has("key") ||
					q.Get("offset") != strconv.Itoa(page*50) || q.Get("limit") != "50" ||
					q.Get("mature") != "true" || q.Get("expired") != "false" || q.Get("sort") != "-publish" {
					t.Error("unexpected pagination or authentication")
				}
				count := 50
				if page == 1 && !full {
					count = 1
				}
				data := make([]map[string]int, count)
				for i := range data {
					data[i] = map[string]int{"id": page*50 + i + 1}
				}
				_ = json.NewEncoder(w).Encode(data)
			}))
			defer server.Close()
			c := New(Options{APIKey: key, APIBase: server.URL, Interval: time.Nanosecond})
			got, err := c.Giveaways(t.Context())
			if full {
				if err == nil || got != nil || calls.Load() != 10 {
					t.Fatalf("page cap exposed a partial result or sent too many requests: %v, %d", err, calls.Load())
				}
			} else if err != nil || len(got) != 51 || got[50].ID != 51 || calls.Load() != 2 {
				t.Fatalf("unexpected pagination: %v, %d items, %d calls", err, len(got), calls.Load())
			}
		})
	}
}

func TestLookupRetryAfter(t *testing.T) {
	const id = "11111111-2222-4333-8444-555555555555"
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var got []string
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil || len(got) != 1 || got[0] != id ||
			r.Method != "POST" || r.URL.Path != "/lookup/shop/61/id/v1" {
			t.Error("invalid lookup batch")
		}
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		fmt.Fprintf(w, "{%q:[\"app/220\"],\"aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee\":null}", id)
	}))
	defer server.Close()
	c := New(Options{APIKey: rand.Text(), APIBase: server.URL, Interval: time.Nanosecond})
	start := time.Now()
	got, err := c.Lookup(t.Context(), 61, []string{id})
	if err != nil || len(got[id]) != 1 || got[id][0] != "app/220" || calls.Load() != 2 || time.Since(start) < time.Second {
		t.Fatalf("unexpected lookup result %v, %v", got, err)
	}
}

func TestRefusesCrossOriginRedirect(t *testing.T) {
	var received atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		received.Store(true)
		_, _ = w.Write([]byte("[]"))
	}))
	defer other.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusFound)
	}))
	defer server.Close()
	key := rand.Text()
	c := New(Options{APIKey: key, APIBase: server.URL})
	_, err := c.Giveaways(t.Context())
	if err == nil || received.Load() || bytes.Contains([]byte(err.Error()), []byte(key)) {
		t.Fatalf("redirect was accepted or error contained credentials")
	}
}

func TestRetryAfterIsCapped(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for raw, want := range map[string]time.Duration{
		"7": 7 * time.Second, "86400": time.Minute, "18446744073709551615": time.Minute,
		now.Add(20 * time.Second).Format(http.TimeFormat): 20 * time.Second,
		now.AddDate(50, 0, 0).Format(http.TimeFormat):     time.Minute,
		now.Add(-time.Hour).Format(http.TimeFormat):       0,
		"": 5 * time.Second, "soon": 5 * time.Second,
	} {
		if got := retryAfter(raw, now); got != want {
			t.Errorf("retryAfter(%q) = %s, want %s", raw, got, want)
		}
	}
}

func TestRepeatedRateLimitIsReported(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()
	c := New(Options{APIKey: rand.Text(), APIBase: server.URL, Interval: time.Nanosecond})
	if _, err := c.Giveaways(t.Context()); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v, want ErrRateLimited", err)
	}
}
