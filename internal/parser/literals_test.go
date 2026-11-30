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
	"testing"
)

func TestShortenLiterals(t *testing.T) {
	long := strings.Repeat("7", 120)
	for _, c := range []struct{ in, want string }{
		// sysbench-style INSERT: both long values shortened, short ones and numbers kept
		{"INSERT INTO sbtest2 (id, k, c, pad) VALUES (49860, 49778, '" + long + "', '" + long[:60] + "')",
			"INSERT INTO sbtest2 (id, k, c, pad) VALUES (49860, 49778, '7777777777777777…', '7777777777777777…')"},
		{"UPDATE t SET c='short' WHERE id=1", "UPDATE t SET c='short' WHERE id=1"},
		// exactly 40 characters is kept, 41 shortened
		{"x='" + long[:40] + "'", "x='" + long[:40] + "'"},
		{"x='" + long[:41] + "'", "x='7777777777777777…'"},
		// double-quoted strings too; backtick identifiers never touched
		{"SELECT \"" + long + "\" FROM `" + long + "`", "SELECT \"7777777777777777…\" FROM `" + long + "`"},
		// a quote inside an identifier does not open a literal
		{"INSERT INTO `we'ird` VALUES ('" + long + "')", "INSERT INTO `we'ird` VALUES ('7777777777777777…')"},
		// escapes count as one character and are not split; the quote inside does not end the literal
		{`v='` + strings.Repeat(`\'`, 50) + `'`, `v='` + strings.Repeat(`\'`, 16) + `…'`},
		{`v='` + strings.Repeat(`''`, 50) + `'`, `v='` + strings.Repeat(`''`, 16) + `…'`},
		// multi-byte characters are not split
		{"v='" + strings.Repeat("ż", 50) + "'", "v='" + strings.Repeat("ż", 16) + "…'"},
		// unterminated literal (capped statement) is left as is
		{"v='" + long, "v='" + long},
		{"no literals at all", "no literals at all"},
	} {
		if got := ShortenLiterals(c.in); got != c.want {
			t.Errorf("ShortenLiterals(%.60q…)\n got  %q\n want %q", c.in, got, c.want)
		}
	}
}
