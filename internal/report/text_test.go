// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Przemysław Malkowski
//
// This program is free software: you can redistribute it and/or modify it
// under the terms of the GNU General Public License as published by the Free
// Software Foundation, either version 3 of the License, or (at your option)
// any later version. See the LICENSE file for the full license text.

package report

import (
	"os"
	"strings"
	"testing"

	"binlogsum/internal/parser"
)

func render(t *testing.T, o TextOptions) string {
	t.Helper()
	f, err := os.Open("../../testdata/mariadb-11.4.decoded.log")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	s, err := parser.Parse(f, "fixture", "test")
	if err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	Text(&sb, s, BuildBuckets(s, 10), o)
	return sb.String()
}

func TestTextFull(t *testing.T) {
	brief := render(t, TextOptions{TopTables: 1})
	if strings.Contains(brief, "┃ transactions") {
		t.Error("default report must not list transactions")
	}
	if strings.Contains(brief, "t1.c ") {
		t.Error("--top 1 should list only the busiest table")
	}

	full := render(t, TextOptions{TopTables: 1, Full: true})
	for _, want := range []string{
		"┃ transactions (12)",
		"t1.c ", "t1.m ", // every table, despite TopTables=1
		"gtid 0-100-5  xid 11",
		"ROW  ·  325 B  ·  pos 1167 → 1492",
		"3  (2 ins / 1 upd / 0 del)",
		"updated     t1.c, t1.p",
		"query 1/2   INSERT INTO c VALUES (1,1),(2,2)",
		"query 2/2   UPDATE p SET v='z' WHERE id=3",
		"statements  1 in STATEMENT format",
		"DCL  ·  grant",
		"ALTER TABLE p ADD COLUMN w INT",
	} {
		if !strings.Contains(full, want) {
			t.Errorf("full report missing %q", want)
		}
	}
	if strings.Contains(full, "\x1b[") {
		t.Error("color disabled but ANSI escapes present")
	}
}
