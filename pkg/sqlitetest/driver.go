// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

//go:build cgo

// Package sqlitetest provides the SQLite driver for tests whose SQL calls NOW().
package sqlitetest

import (
	"database/sql"
	"time"

	"github.com/mattn/go-sqlite3"
)

// Driver is the name of a go-sqlite3 driver with a now() function. SQLite has
// none, and content.ContentQuery.Published compares published_at with NOW().
// The function returns the format go-sqlite3 uses for bound time.Time values,
// so for UTC times the text comparison orders them correctly.
const Driver = "sqlite3_gopress_now"

func init() {
	sql.Register(Driver, &sqlite3.SQLiteDriver{ConnectHook: func(conn *sqlite3.SQLiteConn) error {
		return conn.RegisterFunc("now", func() string {
			return time.Now().UTC().Format(sqlite3.SQLiteTimestampFormats[0])
		}, false)
	}})
}
