// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func newKey(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(env(map[string]string{EnvMasterKey: newKey(t, 32)}), Options{RequireMasterKey: true})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DataDir != "/data" || cfg.Listen != ":8080" || cfg.LogFormat != "text" || cfg.BaseURL != "" {
		t.Fatalf("unexpected defaults: %v", cfg)
	}
	if len(cfg.MasterKey) != MasterKeyLen {
		t.Fatalf("master key length %d", len(cfg.MasterKey))
	}
	if cfg.Source(SettingListen) != SourceDefault || cfg.Source(SettingMasterKey) != SourceEnv {
		t.Fatalf("unexpected sources")
	}
}

func TestMasterKeyValidation(t *testing.T) {
	short := newKey(t, 16)
	cases := map[string]string{
		"missing":   "",
		"not b64":   "this is not base64!!",
		"too short": short,
		"too long":  newKey(t, 48),
	}
	for name, key := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Load(env(map[string]string{EnvMasterKey: key}), Options{RequireMasterKey: true})
			if err == nil {
				t.Fatal("expected error")
			}
			if key != "" && strings.Contains(err.Error(), key) {
				t.Fatalf("error leaks the key: %v", err)
			}
		})
	}
}

func TestMasterKeyOptional(t *testing.T) {
	cfg, err := Load(env(nil), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MasterKey != nil {
		t.Fatal("key should be unset")
	}
}

func TestFilePrecedenceAndSources(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ggl.yaml")
	yml := "listen: \":9000\"\ndata_dir: /srv/ggl\nlog_format: json\n"
	if err := os.WriteFile(path, []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(env(map[string]string{
		EnvConfig:    path,
		EnvListen:    ":7000", // env beats file
		EnvBaseURL:   "https://ggl.example.com",
		EnvMasterKey: newKey(t, 32),
	}), Options{RequireMasterKey: true})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Source{
		SettingListen:    SourceEnv,
		SettingDataDir:   SourceFile,
		SettingLogFormat: SourceFile,
		SettingBaseURL:   SourceEnv,
	}
	for k, v := range want {
		if got := cfg.Source(k); got != v {
			t.Errorf("source of %s = %s, want %s", k, got, v)
		}
	}
	if cfg.Listen != ":7000" || cfg.DataDir != "/srv/ggl" || cfg.LogFormat != "json" {
		t.Fatalf("unexpected values: %v", cfg)
	}
}

func TestFileRejectsUnknownKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ggl.yaml")
	// Secrets must not be configurable through the file.
	if err := os.WriteFile(path, []byte("master_key: abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(env(map[string]string{EnvConfig: path}), Options{}); err == nil {
		t.Fatal("expected error for unknown key")
	}
}

func TestEmptyEnvCountsAsUnset(t *testing.T) {
	cfg, err := Load(env(map[string]string{EnvListen: "", EnvBaseURL: ""}), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":8080" || cfg.Source(SettingListen) != SourceDefault {
		t.Fatalf("empty env must not override defaults: %v", cfg)
	}
}

func TestInvalidValues(t *testing.T) {
	for k, v := range map[string]string{EnvLogFormat: "xml", EnvBaseURL: "not a url"} {
		if _, err := Load(env(map[string]string{k: v}), Options{}); err == nil {
			t.Errorf("%s=%q should fail", k, v)
		}
	}
}

func TestStringRedactsKey(t *testing.T) {
	k := newKey(t, 32)
	cfg, err := Load(env(map[string]string{EnvMasterKey: k}), Options{RequireMasterKey: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cfg.String(), k) {
		t.Fatal("String leaks key")
	}
}

func TestTrustedProxies(t *testing.T) {
	cfg, err := Load(env(map[string]string{EnvTrustedProxies: " 10.0.0.0/8, 192.168.1.5 ,fd00::/8"}), Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"10.0.0.0/8", "192.168.1.5/32", "fd00::/8"}
	if len(cfg.TrustedProxies) != len(want) {
		t.Fatalf("got %v", cfg.TrustedProxies)
	}
	for i, w := range want {
		if cfg.TrustedProxies[i].String() != w {
			t.Errorf("proxy %d = %s, want %s", i, cfg.TrustedProxies[i], w)
		}
	}
	if cfg.Source(SettingTrustedProxies) != SourceEnv {
		t.Error("source should be env")
	}

	def, err := Load(env(nil), Options{})
	if err != nil || len(def.TrustedProxies) != 0 {
		t.Fatalf("default must trust no proxy: %v %v", def.TrustedProxies, err)
	}

	for _, bad := range []string{"nonsense", "10.0.0.0/33", "10.0.0.0/8,,"} {
		if _, err := Load(env(map[string]string{EnvTrustedProxies: bad}), Options{}); err == nil {
			t.Errorf("%q should fail", bad)
		}
	}
}

func TestTrustedProxiesFromFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ggl.yaml")
	if err := os.WriteFile(path, []byte("trusted_proxies: \"172.16.0.0/12\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(env(map[string]string{EnvConfig: path}), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.TrustedProxies) != 1 || cfg.TrustedProxies[0].String() != "172.16.0.0/12" || cfg.Source(SettingTrustedProxies) != SourceFile {
		t.Fatalf("got %v", cfg.TrustedProxies)
	}
}

func TestTrustCFConnectingIP(t *testing.T) {
	key := newKey(t, 32)
	cfg, err := Load(env(map[string]string{EnvMasterKey: key}), Options{RequireMasterKey: true})
	if err != nil || cfg.TrustCFConnectingIP {
		t.Fatalf("default = %v, %v; want off", cfg.TrustCFConnectingIP, err)
	}
	for _, v := range []string{"true", "1", " TRUE "} {
		cfg, err = Load(env(map[string]string{EnvMasterKey: key, EnvTrustCFConnectingIP: v}), Options{RequireMasterKey: true})
		if err != nil || !cfg.TrustCFConnectingIP {
			t.Fatalf("%q = %v, %v; want on", v, cfg.TrustCFConnectingIP, err)
		}
	}
	cfg, err = Load(env(map[string]string{EnvMasterKey: key, EnvTrustCFConnectingIP: "false"}), Options{RequireMasterKey: true})
	if err != nil || cfg.TrustCFConnectingIP {
		t.Fatalf("false = %v, %v", cfg.TrustCFConnectingIP, err)
	}
	if _, err = Load(env(map[string]string{EnvMasterKey: key, EnvTrustCFConnectingIP: "maybe"}), Options{RequireMasterKey: true}); err == nil || !strings.Contains(err.Error(), EnvTrustCFConnectingIP) {
		t.Fatalf("invalid value error = %v", err)
	}
}

func TestProxyWarning(t *testing.T) {
	key := newKey(t, 32)
	load := func(m map[string]string) Config {
		m[EnvMasterKey] = key
		cfg, err := Load(env(m), Options{RequireMasterKey: true})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	if w := load(map[string]string{EnvBaseURL: "https://ggl.example.com"}).ProxyWarning(); !strings.Contains(w, EnvTrustedProxies) {
		t.Fatalf("https without trusted proxies: warning = %q", w)
	}
	for name, m := range map[string]map[string]string{
		"proxies set": {EnvBaseURL: "https://ggl.example.com", EnvTrustedProxies: "172.18.0.0/16"},
		"http":        {EnvBaseURL: "http://localhost:8080"},
		"no base url": {},
	} {
		if w := load(m).ProxyWarning(); w != "" {
			t.Fatalf("%s: unexpected warning %q", name, w)
		}
	}
}

func TestTrustCFConnectingIPFromFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ggl.yaml")
	if err := os.WriteFile(path, []byte("trust_cf_connecting_ip: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(env(map[string]string{EnvConfig: path}), Options{})
	if err != nil || !cfg.TrustCFConnectingIP || cfg.Source(SettingTrustCFConnectingIP) != SourceFile {
		t.Fatalf("file value = %v (%s), %v", cfg.TrustCFConnectingIP, cfg.Source(SettingTrustCFConnectingIP), err)
	}
	cfg, err = Load(env(map[string]string{EnvConfig: path, EnvTrustCFConnectingIP: "false"}), Options{})
	if err != nil || cfg.TrustCFConnectingIP {
		t.Fatalf("env must override the file: %v, %v", cfg.TrustCFConnectingIP, err)
	}
}
