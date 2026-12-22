// SPDX-License-Identifier: AGPL-3.0-or-later

package users

import (
	"database/sql"
	"errors"
)

func apierrIsNoRows(err error) bool { return errors.Is(err, sql.ErrNoRows) }
