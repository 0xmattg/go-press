// Copyright (c) 2026 0xmattg and GoPress contributors
// SPDX-License-Identifier: MIT

//go:build !cgo

// Package sqlitetest provides the SQLite driver for tests whose SQL calls NOW().
package sqlitetest

import _ "github.com/mattn/go-sqlite3"

// Driver is go-sqlite3's own driver here. Without cgo it fails every statement
// with "go-sqlite3 requires cgo", which the tests turn into a skip.
const Driver = "sqlite3"
