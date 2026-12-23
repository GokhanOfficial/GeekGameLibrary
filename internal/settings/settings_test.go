// SPDX-License-Identifier: AGPL-3.0-or-later

package settings

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/apierr"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/auth"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/config"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db/dbtest"
)

func newSvc(t *testing.T, env map[string]string) *Service {
	t.Helper()
	return newSvcWith(t, Options{Getenv: func(k string) string { return env[k] }})
}

func newSvcWith(t *testing.T, o Options) *Service {
	t.Helper()
	conn := dbtest.Open(t)
	s, err := New(conn, o)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// configSvc builds the service the way cmd/ggl does: internal/config loads the
// environment and the file, and its values are handed over as fixed.
func configSvc(t *testing.T, getenv func(string) string) *Service {
	t.Helper()
	cfg, err := config.Load(getenv, config.Options{})
	if err != nil {
		t.Fatal(err)
	}
	fixed := map[string]Fixed{}
	if raw, src, ok := cfg.SyncIntervalOverride(); ok {
		fixed[KeySyncInterval] = Fixed{Value: raw, Source: string(src)}
	}
	return newSvcWith(t, Options{Getenv: getenv, Fixed: fixed})
}

func patch(t *testing.T, s *Service, body string) (map[string]Entry, error) {
	t.Helper()
	var in map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &in); err != nil {
		t.Fatal(err)
	}
	return s.Patch(context.Background(), in)
}

func TestDefaultsAndShape(t *testing.T) {
	s := newSvc(t, nil)
	all, err := s.All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if e := all["sync.interval"]; e.Value != "12h" || e.Locked || e.Source != SourceDefault {
		t.Fatalf("sync.interval = %+v", e)
	}
	for _, key := range []string{"steam.api_key", "igdb.client_secret"} {
		e := all[key]
		if m, ok := e.Value.(map[string]bool); !ok || m["set"] || !e.Locked {
			t.Fatalf("%s = %+v", key, e)
		}
	}
	if e := all["igdb.client_id"]; e.Value != nil || !e.Locked {
		t.Fatalf("igdb.client_id = %+v", e)
	}
}

func TestSecretsAreNeverReturned(t *testing.T) {
	const secret = "sekrit-value-123"
	s := newSvc(t, map[string]string{"GGL_STEAM_API_KEY": secret, "GGL_IGDB_CLIENT_SECRET": secret, "GGL_IGDB_CLIENT_ID": "public-id"})
	all, _ := s.All(context.Background())
	raw, _ := json.Marshal(all)
	if strings.Contains(string(raw), secret) {
		t.Fatalf("secret leaked: %s", raw)
	}
	if m := all["steam.api_key"].Value.(map[string]bool); !m["set"] || all["steam.api_key"].Source != SourceEnv {
		t.Fatalf("steam.api_key = %+v", all["steam.api_key"])
	}
	if all["igdb.client_id"].Value != "public-id" {
		t.Fatalf("client id = %+v", all["igdb.client_id"])
	}
}

func TestITADKeyStatus(t *testing.T) {
	for _, key := range []string{"", rand.Text()} {
		s := newSvc(t, map[string]string{config.EnvITADAPIKey: key})
		all, err := s.All(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		entry := all[KeyITADAPIKey]
		status, ok := entry.Value.(map[string]bool)
		wantSource := SourceDefault
		if key != "" {
			wantSource = SourceEnv
		}
		if !ok || status["set"] != (key != "") || !entry.Locked || entry.Source != wantSource {
			t.Fatal("expected a locked, redacted ITAD key status")
		}
	}
}

func TestEnvLocksSetting(t *testing.T) {
	s := configSvc(t, func(k string) string {
		if k == config.EnvSyncInterval {
			return "6h"
		}
		return ""
	})
	assertLockedInterval(t, s, "6h", SourceEnv, 6*time.Hour)
}

func TestFileLocksSetting(t *testing.T) {
	path := writeConfig(t, "sync_interval: 8h\n")
	s := configSvc(t, func(k string) string {
		if k == config.EnvConfig {
			return path
		}
		return ""
	})
	assertLockedInterval(t, s, "8h", SourceFile, 8*time.Hour)
}

func TestEnvWinsOverFile(t *testing.T) {
	path := writeConfig(t, "sync_interval: 8h\n")
	s := configSvc(t, func(k string) string {
		switch k {
		case config.EnvConfig:
			return path
		case config.EnvSyncInterval:
			return "3h"
		}
		return ""
	})
	assertLockedInterval(t, s, "3h", SourceEnv, 3*time.Hour)
}

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ggl.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// assertLockedInterval checks the panel view and the effective value of an
// interval fixed by the environment or the file, and that it cannot be patched.
func assertLockedInterval(t *testing.T, s *Service, value, source string, want time.Duration) {
	t.Helper()
	ctx := context.Background()
	all, err := s.All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if e := all[KeySyncInterval]; e.Value != value || !e.Locked || e.Source != source {
		t.Fatalf("sync.interval = %+v, want %q from %s locked", e, value, source)
	}
	if _, err := patch(t, s, `{"sync.interval":"2h"}`); !apierr.Is(err, "setting_locked") {
		t.Fatalf("locked patch = %v", err)
	}
	if d, err := s.Duration(ctx, KeySyncInterval); err != nil || d != want {
		t.Fatalf("effective = %s (err %v), want %s", d, err, want)
	}
}

func TestPatchStoresAndResets(t *testing.T) {
	ctx := context.Background()
	s := newSvc(t, nil)
	all, err := patch(t, s, `{"sync.interval":" 3h "}`)
	if err != nil {
		t.Fatal(err)
	}
	if e := all["sync.interval"]; e.Value != "3h" || e.Locked || e.Source != SourceDB {
		t.Fatalf("after patch = %+v", e)
	}
	if d, _ := s.Duration(ctx, "sync.interval"); d != 3*time.Hour {
		t.Fatalf("effective = %s", d)
	}
	all, err = patch(t, s, `{"sync.interval":null}`) // null resets to the default
	if err != nil || all["sync.interval"].Source != SourceDefault || all["sync.interval"].Value != "12h" {
		t.Fatalf("after reset = %+v %v", all["sync.interval"], err)
	}
	if all, err = patch(t, s, `{}`); err != nil || len(all) != len(registry) {
		t.Fatalf("empty patch = %v %v", all, err)
	}
}

func TestPatchValidation(t *testing.T) {
	s := newSvc(t, nil)
	var ve *auth.ValidationError
	for name, body := range map[string]string{
		"unknown key":  `{"nope":"x"}`,
		"not a string": `{"sync.interval":12}`,
		"not duration": `{"sync.interval":"soon"}`,
		"too small":    `{"sync.interval":"1m"}`,
		"too large":    `{"sync.interval":"1000h"}`,
	} {
		_, err := patch(t, s, body)
		if !errorsAs(err, &ve) {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	if !apierr.Is(func() error { _, err := patch(t, s, `{"steam.api_key":"x"}`); return err }(), "setting_locked") {
		t.Fatal("secrets must not be writable through the panel")
	}
}

func TestPatchIsAtomic(t *testing.T) {
	ctx := context.Background()
	s := newSvc(t, nil)
	if _, err := patch(t, s, `{"sync.interval":"4h","nope":"x"}`); err == nil {
		t.Fatal("bad key accepted")
	}
	if d, _ := s.Duration(ctx, "sync.interval"); d != 12*time.Hour {
		t.Fatalf("partial write: %s", d)
	}
}

func TestInvalidFixedValueFailsFast(t *testing.T) {
	conn := newSvc(t, nil).db
	for _, v := range []string{"abc", "10m", "1s", "9999h"} {
		if _, err := New(conn, Options{Fixed: map[string]Fixed{KeySyncInterval: {Value: v, Source: SourceEnv}}}); err == nil {
			t.Fatalf("sync interval %q accepted", v)
		}
	}
	if _, err := New(conn, Options{Fixed: map[string]Fixed{KeySyncInterval: {Value: "6h", Source: SourceDB}}}); err == nil {
		t.Fatal("an unknown source must be rejected")
	}
	if _, err := New(conn, Options{Fixed: map[string]Fixed{"nope": {Value: "6h", Source: SourceEnv}}}); err == nil {
		t.Fatal("an unknown key must be rejected")
	}
}

func TestIntervalRangeMatchesConfig(t *testing.T) {
	s := newSvc(t, nil)
	for _, ok := range []string{"15m", "720h", "12h"} {
		if _, err := patch(t, s, `{"sync.interval":"`+ok+`"}`); err != nil {
			t.Fatalf("%q rejected: %v", ok, err)
		}
	}
	var ve *auth.ValidationError
	for _, bad := range []string{"14m", "721h", "30d"} {
		if _, err := patch(t, s, `{"sync.interval":"`+bad+`"}`); !errorsAs(err, &ve) {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestGiveawaySourcesStatusIsLocked(t *testing.T) {
	s := newSvcWith(t, Options{Fixed: map[string]Fixed{
		KeyGiveawaySources: {Value: "", Source: SourceFile},
	}})
	all, err := s.All(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := all[KeyGiveawaySources]; got.Value != "" || got.Source != SourceFile || !got.Locked {
		t.Fatalf("giveaway.sources = %+v", got)
	}
	if _, err := patch(t, s, `{"giveaway.sources":"epic"}`); err == nil {
		t.Fatal("enabled giveaway sources accepted a panel override")
	}
}
