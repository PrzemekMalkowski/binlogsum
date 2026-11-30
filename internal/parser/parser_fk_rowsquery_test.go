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

func bt(s string) string { return "`" + s + "`" }

// TestForeignKeyTablesExcluded verifies that tables which only appear as
// Table_map events (e.g. MySQL 9.7 USE_SQL_FOREIGN_KEY_F emits a Table_map for
// every FK-referenced table even when no row changes) are NOT listed among the
// transaction's modified tables. Only tables with an actual row image count.
func TestForeignKeyTablesExcluded(t *testing.T) {
	input := strings.Join([]string{
		"#260628 20:29:55 server id 1  end_log_pos 354 CRC32 0x11111111 \tQuery\tthread_id=1\texec_time=0\tBEGIN",
		"BEGIN",
		"/*!*/;",
		"# at 354",
		"#260628 20:29:55 server id 1  end_log_pos 439 CRC32 0x245248cd \tTable_map: " + bt("test") + "." + bt("orders") + " mapped to number 154",
		"# has_generated_invisible_primary_key=0",
		"# at 439",
		"#260628 20:29:55 server id 1  end_log_pos 548 CRC32 0x270d95be \tTable_map: " + bt("test") + "." + bt("order_items") + " mapped to number 155",
		"# has_generated_invisible_primary_key=0",
		"# at 548",
		"#260628 20:29:55 server id 1  end_log_pos 597 CRC32 0x7b1316d9 \tDelete_rows: table id 154 flags: STMT_END_F USE_SQL_FOREIGN_KEY_F",
		"### DELETE FROM " + bt("test") + "." + bt("orders"),
		"### WHERE",
		"###   @1=5 /* INT meta=0 nullable=0 is_null=0 */",
		"# at 597",
		"#260628 20:29:55 server id 1  end_log_pos 628 CRC32 0x9dfb064e \tXid = 7314931",
		"COMMIT/*!*/;",
		"# at 628",
		"",
	}, "\n")

	s, err := Parse(strings.NewReader(input), "fk.binlog", "0.1.0")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(s.Transactions) != 1 {
		t.Fatalf("transactions = %d, want 1", len(s.Transactions))
	}
	got := s.Transactions[0].Tables
	if len(got) != 1 || got[0] != "test.orders" {
		t.Errorf("txn tables = %v, want [test.orders] (order_items is FK-only)", got)
	}
	ref := s.Transactions[0].TablesReferenced
	if len(ref) != 1 || ref[0] != "test.order_items" {
		t.Errorf("txn referenced = %v, want [test.order_items]", ref)
	}
	// order_items must not appear in the per-table stats either.
	for _, ts := range s.Tables {
		if ts.Table == "test.order_items" {
			t.Errorf("test.order_items appears in per-table stats but was never modified")
		}
	}
}

// TestRowsQueryCaptured verifies that with binlog_rows_query_log_events enabled,
// the original SQL emitted by the Rows_query event is attached to the
// transaction.
func TestRowsQueryCaptured(t *testing.T) {
	input := strings.Join([]string{
		"#260628 20:37:39 server id 1  end_log_pos 740 CRC32 0x00000001 \tQuery\tthread_id=1\texec_time=0\tBEGIN",
		"BEGIN",
		"/*!*/;",
		"# at 741",
		"#260628 20:37:39 server id 1  end_log_pos 815 CRC32 0x1d14f838 \tRows_query",
		"# INSERT INTO order_items VALUES (5, 1, 'Widget', 5)",
		"# at 815",
		"#260628 20:37:39 server id 1  end_log_pos 924 CRC32 0xa71fe719 \tTable_map: " + bt("test") + "." + bt("order_items") + " mapped to number 155",
		"# has_generated_invisible_primary_key=0",
		"# at 924",
		"#260628 20:37:39 server id 1  end_log_pos 980 CRC32 0xeb371517 \tWrite_rows: table id 155 flags: STMT_END_F USE_SQL_FOREIGN_KEY_F",
		"### INSERT INTO " + bt("test") + "." + bt("order_items"),
		"### SET",
		"###   @1=5 /* INT meta=0 nullable=0 is_null=0 */",
		"# at 980",
		"#260628 20:37:39 server id 1  end_log_pos 1011 CRC32 0x36a57e67 \tXid = 7314941",
		"COMMIT/*!*/;",
		"# at 1011",
		"",
	}, "\n")

	s, err := Parse(strings.NewReader(input), "rq.binlog", "0.1.0")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(s.Transactions) != 1 {
		t.Fatalf("transactions = %d, want 1", len(s.Transactions))
	}
	q := s.Transactions[0].Queries
	want := "INSERT INTO order_items VALUES (5, 1, 'Widget', 5)"
	if len(q) != 1 || q[0] != want {
		t.Errorf("txn queries = %v, want [%q]", q, want)
	}
	// The "# has_generated_invisible_primary_key=0" comment after Table_map must
	// not be mistaken for query text.
	for _, got := range q {
		if strings.Contains(got, "has_generated_invisible_primary_key") {
			t.Errorf("captured a non-query comment line: %q", got)
		}
	}
}
