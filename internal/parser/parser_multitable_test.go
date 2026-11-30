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

// TestMultiTableAttribution guards per-table write counts for a transaction that
// touches more than one table.
//
// Each "### INSERT/UPDATE/DELETE `db`.`tbl`" line names the table it modifies,
// and that name is authoritative. The earlier behaviour attributed every row
// change to a table resolved indirectly from the row event's numeric "table id"
// (table id -> table-map -> curTable). That table map is global to the parser and
// mysqlbinlog reuses table-map ids, so the indirection can resolve to a stale or
// overwritten table and collapse a whole multi-table transaction onto one table.
//
// The input below makes the two sources disagree on purpose: both tables are
// mapped to the SAME numeric id (100) before the row events, so the id-based path
// resolves every row to whichever table was mapped last (film_actor), while the
// statement lines still name the real table. With the fix the counts follow the
// statement lines; without it film's update is misattributed to film_actor and
// this test fails (film_actor upd=3, film absent).
func TestMultiTableAttribution(t *testing.T) {
	bt := func(s string) string { return "`" + s + "`" } // backtick helper
	input := strings.Join([]string{
		"# at 285",
		"#260627 21:09:41 server id 1  end_log_pos 285 CRC32 0x00000003 \tQuery\tthread_id=10\texec_time=0\tBEGIN",
		"BEGIN",
		"/*!*/;",
		"# at 300",
		"#260627 21:09:41 server id 1  end_log_pos 350 CRC32 0x00000004 \tTable_map: " + bt("sakila") + "." + bt("film") + " mapped to number 100",
		"# at 350",
		"#260627 21:09:41 server id 1  end_log_pos 360 CRC32 0x00000044 \tTable_map: " + bt("sakila") + "." + bt("film_actor") + " mapped to number 100",
		"# at 360",
		"#260627 21:09:41 server id 1  end_log_pos 420 CRC32 0x00000005 \tUpdate_rows: table id 100 flags: STMT_END_F",
		"### UPDATE " + bt("sakila") + "." + bt("film"),
		"### WHERE",
		"###   @1=1",
		"### SET",
		"###   @1=1",
		"# at 480",
		"#260627 21:09:41 server id 1  end_log_pos 560 CRC32 0x00000007 \tUpdate_rows: table id 100 flags: STMT_END_F",
		"### UPDATE " + bt("sakila") + "." + bt("film_actor"),
		"###   @1=1",
		"### UPDATE " + bt("sakila") + "." + bt("film_actor"),
		"###   @1=2",
		"# at 560",
		"#260627 21:09:41 server id 1  end_log_pos 620 CRC32 0x00000008 \tDelete_rows: table id 100 flags: STMT_END_F",
		"### DELETE FROM " + bt("sakila") + "." + bt("film_actor"),
		"###   @1=3",
		"# at 620",
		"#260627 21:09:21 server id 1  end_log_pos 660 CRC32 0x00000009 \tXid = 33",
		"COMMIT/*!*/;",
		"# at 660",
		"",
	}, "\n")

	s, err := Parse(strings.NewReader(input), "multitable.binlog", "0.1.0")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	// Collect per-table {ins, upd, del} into a plain map so the test does not
	// depend on the model package or on Tables ordering.
	got := map[string][3]int{}
	for _, ts := range s.Tables {
		got[ts.Table] = [3]int{ts.Inserted, ts.Updated, ts.Deleted}
	}

	want := map[string][3]int{
		"sakila.film":       {0, 1, 0},
		"sakila.film_actor": {0, 2, 1},
	}

	for tbl, w := range want {
		g, ok := got[tbl]
		if !ok {
			t.Errorf("table %q missing from per-table stats (got %v)", tbl, got)
			continue
		}
		if g != w {
			t.Errorf("table %q stats = {ins:%d upd:%d del:%d}, want {ins:%d upd:%d del:%d}",
				tbl, g[0], g[1], g[2], w[0], w[1], w[2])
		}
	}

	// Nothing should be attributed to an empty or unexpected table key.
	for tbl := range got {
		if _, ok := want[tbl]; !ok {
			t.Errorf("unexpected table %q in per-table stats: %v", tbl, got[tbl])
		}
	}
}
