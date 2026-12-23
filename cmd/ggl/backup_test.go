// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/db"
)

func TestBackupCommand(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	env := func(k string) string {
		return map[string]string{"GGL_DATA_DIR": dataDir}[k]
	}
	exec := func(args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		code := run(append([]string{"backup"}, args...), env, &out, &errOut)
		return code, strings.TrimSpace(out.String()), errOut.String()
	}

	// Without a database it must not create one.
	if code, _, _ := exec(); code != 1 {
		t.Fatalf("exit %d without a database, want 1", code)
	}
	if entries, _ := os.ReadDir(dataDir); len(entries) != 0 {
		t.Fatalf("created %v", entries)
	}

	conn, err := db.Open(t.Context(), dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := db.Migrate(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	code, path, msg := exec()
	if code != 0 || filepath.Dir(path) != db.BackupDir(dataDir) {
		t.Fatalf("exit %d, path %q, %s", code, path, msg)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	if code, path, msg := exec("--dir", other, "--keep", "3"); code != 0 || filepath.Dir(path) != other {
		t.Fatalf("exit %d, path %q, %s", code, path, msg)
	}
	for _, args := range [][]string{{"--keep", "-1"}, {"extra"}, {"--bogus"}} {
		if code, _, _ := exec(args...); code != 2 {
			t.Errorf("backup %v: exit %d, want 2", args, code)
		}
	}
}
