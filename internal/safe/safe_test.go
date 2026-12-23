// SPDX-License-Identifier: AGPL-3.0-or-later

package safe

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

func TestCall(t *testing.T) {
	var out bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	want := errors.New("plain")
	if err := Call(func() error { return want }); !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
	if err := Call(func() error { return nil }); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if out.Len() != 0 {
		t.Fatalf("logged without a panic: %s", out.String())
	}

	err := Call(func() error {
		var s []int
		_ = s[len(out.String())] // index out of range
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "index out of range") {
		t.Fatalf("err = %v, want the panic", err)
	}
	if !strings.Contains(out.String(), "safe_test.go") {
		t.Fatalf("the log has no stack of the panicking code: %s", out.String())
	}
}
