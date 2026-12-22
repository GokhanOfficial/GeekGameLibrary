// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"slices"
	"strings"
	"testing"
)

func TestKratosSettings(t *testing.T) {
	key := newKey(t, 32)
	load := func(vars map[string]string) (Config, error) {
		vars[EnvMasterKey] = key
		return Load(env(vars), Options{RequireMasterKey: true, RequireKratos: true})
	}
	cfg, err := load(map[string]string{
		EnvKratosPublicURL: "https://id.example.com/", EnvKratosInternalURL: "http://ory-kratos:4433",
		EnvPortalSettingsURL: "https://auth.example.com/settings", EnvAdminEmails: " Ada@Example.com ,, bob@example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	k := cfg.Kratos
	if k.PublicURL != "https://id.example.com" || k.ProxyPath() != "" || k.AdminRoleName != "admin" ||
		!slices.Equal(k.AdminEmails, []string{"ada@example.com", "bob@example.com"}) {
		t.Fatalf("central = %+v", k)
	}
	cfg, err = load(map[string]string{EnvKratosPublicURL: "/_auth/", EnvKratosInternalURL: "http://kratos:4433", EnvAdminRoleName: "owner"})
	if err != nil || cfg.Kratos.ProxyPath() != "/_auth" || cfg.Kratos.AdminRoleName != "owner" || len(cfg.Kratos.AdminEmails) != 0 {
		t.Fatalf("bundled = %+v %v", cfg, err)
	}

	valid := map[string]string{EnvKratosPublicURL: "/_auth", EnvKratosInternalURL: "http://kratos:4433"}
	for name, tc := range map[string]struct{ key, value string }{
		"missing public URL":   {EnvKratosPublicURL, ""},
		"missing internal URL": {EnvKratosInternalURL, ""},
		"path under the API":   {EnvKratosPublicURL, "/api/auth"},
		"root path":            {EnvKratosPublicURL, "/"},
		"path traversal":       {EnvKratosPublicURL, "/_auth/../api"},
		"protocol relative":    {EnvKratosPublicURL, "//id.example.com"},
		"not http":             {EnvKratosPublicURL, "javascript:alert(1)"},
		"internal not a URL":   {EnvKratosInternalURL, "kratos:4433"},
		"portal not http":      {EnvPortalSettingsURL, "javascript:alert(1)"},
		"admin list typo":      {EnvAdminEmails, "ada"},
	} {
		vars := map[string]string{}
		for k, v := range valid {
			vars[k] = v
		}
		vars[tc.key] = tc.value
		if _, err := load(vars); err == nil || !strings.Contains(err.Error(), tc.key) {
			t.Errorf("%s: error = %v, want one naming %s", name, err, tc.key)
		}
	}
	// Commands that do not serve requests work without Kratos.
	if _, err := Load(env(map[string]string{EnvMasterKey: key}), Options{RequireMasterKey: true}); err != nil {
		t.Fatalf("without RequireKratos = %v", err)
	}
}

func TestRemovedEnvNamesLeftovers(t *testing.T) {
	got := RemovedEnv(env(map[string]string{"GGL_OIDC_ISSUER": "https://idp.example.com", "GGL_SETUP_TOKEN": "x", EnvMasterKey: "y"}))
	if !slices.Equal(got, []string{"GGL_SETUP_TOKEN", "GGL_OIDC_ISSUER"}) {
		t.Fatalf("RemovedEnv = %v", got)
	}
}
