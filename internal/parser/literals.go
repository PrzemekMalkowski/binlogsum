// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Przemysław Malkowski
//
// This program is free software: you can redistribute it and/or modify it
// under the terms of the GNU General Public License as published by the Free
// Software Foundation, either version 3 of the License, or (at your option)
// any later version. See the LICENSE file for the full license text.

package parser

import (
	"strings"
	"unicode/utf8"

	"binlogsum/internal/model"
)

// Shortening of long string literals in captured SQL (--query-literals short).
// Long literal values (random payloads, blobs, password hashes) are most of the
// query text of a write-heavy binlog decoded with -vv, and compress poorly;
// the statement shape around them is what matters for an overview.
const (
	LongLiteral = 40 // literals longer than this many characters are shortened...
	KeepLiteral = 16 // ...to this many characters followed by "…"
)

// scanLiteral scans the string literal whose opening quote is q[open]. It
// returns the number of characters of content n, the byte offset just after
// the first KeepLiteral characters (keepEnd, -1 if shorter), and the offset of
// the closing quote (end, -1 if unterminated). A doubled quote or a backslash
// escape counts as one character and is never split; multi-byte UTF-8
// characters are never split either.
func scanLiteral(q string, open int) (n, keepEnd, end int) {
	quote := q[open]
	keepEnd, end = -1, -1
	for j := open + 1; j < len(q); {
		switch ch := q[j]; {
		case ch == quote && j+1 < len(q) && q[j+1] == quote:
			j += 2
		case ch == quote:
			return n, keepEnd, j
		case ch == '\\' && j+1 < len(q):
			_, sz := utf8.DecodeRuneInString(q[j+1:])
			j += 1 + sz
		default:
			_, sz := utf8.DecodeRuneInString(q[j:])
			j += sz
		}
		n++
		if n == KeepLiteral {
			keepEnd = j
		}
	}
	return n, keepEnd, -1
}

// ShortenLiterals returns q with every quoted string literal ('...' or "...")
// longer than LongLiteral characters cut to its first KeepLiteral characters
// and "…", keeping the quotes. Backtick-quoted identifiers are left alone, and
// an unterminated literal (e.g. at the end of a capped statement) is copied
// unchanged.
func ShortenLiterals(q string) string {
	if !strings.ContainsAny(q, `'"`) {
		return q
	}
	var b strings.Builder
	copied := 0 // q[:copied] has been written to b (only once b is in use)
	for i := 0; i < len(q); {
		switch q[i] {
		case '`':
			j := strings.IndexByte(q[i+1:], '`')
			if j < 0 {
				i = len(q)
				continue
			}
			i += j + 2
		case '\'', '"':
			n, keepEnd, end := scanLiteral(q, i)
			if end < 0 {
				i = len(q)
				continue
			}
			if n > LongLiteral {
				if b.Len() == 0 {
					b.Grow(len(q))
				}
				b.WriteString(q[copied:keepEnd])
				b.WriteString("…")
				copied = end // the closing quote goes out with what follows
			}
			i = end + 1
		default:
			i++
		}
	}
	if copied == 0 {
		return q
	}
	b.WriteString(q[copied:])
	return b.String()
}

// ShortenQueryLiterals applies ShortenLiterals to the captured SQL of every
// transaction (the statements as issued; the DDL the server logs is left
// whole) and records it in the summary.
func ShortenQueryLiterals(s *model.Summary) {
	for _, t := range s.Transactions {
		for i, q := range t.Queries {
			t.Queries[i] = ShortenLiterals(q)
		}
	}
	s.QueryLiterals = "short"
}
