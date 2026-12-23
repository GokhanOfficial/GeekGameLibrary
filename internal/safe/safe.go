// SPDX-License-Identifier: AGPL-3.0-or-later

// Package safe keeps a panic in background work from ending the process.
// net/http recovers handler panics; every other goroutine must do it itself.
package safe

import (
	"fmt"
	"log/slog"
	"runtime/debug"
)

// Panicked logs a recovered panic value with its stack and returns it as an
// error. Call it from the deferred function that recovered.
func Panicked(v any) error {
	slog.Error("recovered from a panic", "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
	return fmt.Errorf("panic: %v", v)
}

// Call runs fn and returns a panic in it as an error.
func Call(fn func() error) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = Panicked(v)
		}
	}()
	return fn()
}
