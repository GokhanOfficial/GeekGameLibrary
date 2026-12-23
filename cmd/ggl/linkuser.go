// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"

	"github.com/GokhanOfficial/GeekGameLibrary/internal/auth"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/config"
	"github.com/GokhanOfficial/GeekGameLibrary/internal/db"
)

var identityIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

// linkUser points an existing user at a Kratos identity, for accounts that
// cannot be matched automatically (former local username/password accounts, or
// an identity that was deleted and created again).
func linkUser(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) != 2 || !identityIDPattern.MatchString(args[1]) {
		fmt.Fprintln(stderr, "Usage: ggl link-user <username> <identity-id>")
		return 2
	}
	cfg, err := config.Load(getenv, config.Options{})
	if err != nil {
		fmt.Fprintf(stderr, "ggl link-user: configuration error: %v\n", err)
		return 1
	}
	ctx := context.Background()
	conn, err := db.Open(ctx, cfg.DataDir)
	if err != nil {
		fmt.Fprintf(stderr, "ggl link-user: %v\n", err)
		return 1
	}
	defer conn.Close()
	if _, _, err := db.Upgrade(ctx, conn, cfg.DataDir); err != nil {
		fmt.Fprintf(stderr, "ggl link-user: %v\n", err)
		return 1
	}
	err = auth.NewService(auth.ServiceDeps{DB: conn}).LinkUser(ctx, args[0], args[1])
	if errors.Is(err, auth.ErrNotFound) {
		fmt.Fprintf(stderr, "ggl link-user: no user named %q\n", args[0])
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "ggl link-user: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "User %q now signs in with identity %s.\n", args[0], args[1])
	return 0
}
