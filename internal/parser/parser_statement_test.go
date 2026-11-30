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

func TestValuesCounter(t *testing.T) {
	cases := []struct {
		sql  string // text after the INSERT/REPLACE keyword
		rows int
		ok   bool
	}{
		{" INTO t VALUES (1)", 1, true},
		{" INTO t VALUES(1),(2),(3)", 3, true},
		{" INTO t (a, b) VALUES (1, 'x'), (2, 'y')", 2, true},
		{" INTO t VALUE (1)", 1, true},
		{" into t values (1),\n  (2),\n  (3)", 3, true},
		{" INTO t VALUES ('a),(b'), ('c\\'),(')", 2, true},
		{` INTO t VALUES ("a),(b"), ('it''s')`, 2, true},
		{" INTO t VALUES (CONCAT('a', ('b'))), (NOW())", 2, true},
		{" INTO `values` (`set`) VALUES (1),(2)", 2, true},
		{" INTO t VALUES (1),(2) ON DUPLICATE KEY UPDATE a=VALUES(a)", 2, true},
		{" INTO t VALUES (1),(2) AS new ON DUPLICATE KEY UPDATE a=new.a", 2, true},
		{" INTO t VALUES ROW(1,2), ROW(3,4)", 2, true},
		{" INTO t SET a=1, b=(2)", 1, true},
		{" LOW_PRIORITY IGNORE INTO t VALUES (1)", 1, true},
		{" INTO t SELECT * FROM u", 0, false},
		{" INTO t (SELECT * FROM u)", 0, false},
		{" INTO t (a) SELECT a FROM u", 0, false},
		{" INTO t TABLE u", 0, false},
	}
	for _, c := range cases {
		var v valuesCounter
		v.feed([]byte(c.sql))
		n, ok := v.result()
		if n != c.rows || ok != c.ok {
			t.Errorf("%q: got (%d,%v), want (%d,%v)", c.sql, n, ok, c.rows, c.ok)
		}
	}
	// Feeding byte by byte must give the same answer as feeding at once.
	var v valuesCounter
	for _, b := range []byte(" INTO t VALUES (1,'a,b'),(2,'c')") {
		v.feed([]byte{b})
	}
	if n, ok := v.result(); n != 2 || !ok {
		t.Errorf("bytewise: got (%d,%v)", n, ok)
	}
}

// TestStatementFormat covers STATEMENT-format DML in MySQL-style output:
// a multi-statement transaction, a multi-line INSERT, statements whose row
// count is unknown, an autocommitted statement outside BEGIN..COMMIT, and
// transaction sizes taken from the "# at" positions.
func TestStatementFormat(t *testing.T) {
	input := strings.Join([]string{
		"# at 100",
		"#260701 10:00:00 server id 1  end_log_pos 180 CRC32 0x1 \tQuery\tthread_id=1\texec_time=0\terror_code=0",
		"SET TIMESTAMP=1782900000/*!*/;",
		"BEGIN",
		"/*!*/;",
		"# at 180",
		"#260701 10:00:00 server id 1  end_log_pos 300 CRC32 0x2 \tQuery\tthread_id=1\texec_time=0\terror_code=0",
		"use `shop`/*!*/;",
		"SET TIMESTAMP=1782900000/*!*/;",
		"INSERT INTO orders (id, note) VALUES",
		"  (1, 'a (b), c'),",
		"  (2, 'd')",
		"/*!*/;",
		"# at 300",
		"#260701 10:00:00 server id 1  end_log_pos 400 CRC32 0x3 \tQuery\tthread_id=1\texec_time=0\terror_code=0",
		"SET TIMESTAMP=1782900000/*!*/;",
		"UPDATE `shop`.`items` SET qty=qty-1 WHERE id IN (1,2)",
		"/*!*/;",
		"# at 400",
		"#260701 10:00:00 server id 1  end_log_pos 480 CRC32 0x4 \tQuery\tthread_id=1\texec_time=0\terror_code=0",
		"SET TIMESTAMP=1782900000/*!*/;",
		"insert into audit select * from orders",
		"/*!*/;",
		"# at 480",
		"#260701 10:00:00 server id 1  end_log_pos 511 CRC32 0x5 \tXid = 42",
		"COMMIT/*!*/;",
		"# at 511",
		"#260701 10:00:05 server id 1  end_log_pos 600 CRC32 0x6 \tQuery\tthread_id=1\texec_time=0\terror_code=0",
		"SET TIMESTAMP=1782900005/*!*/;",
		"DELETE LOW_PRIORITY FROM orders WHERE id=1",
		"/*!*/;",
		"# at 600",
		"#260701 10:00:06 server id 1  end_log_pos 700 CRC32 0x7 \tQuery\tthread_id=1\texec_time=0\terror_code=0",
		"SET TIMESTAMP=1782900006/*!*/;",
		"REPLACE INTO orders VALUES (3, 'e')",
		"/*!*/;",
		"# at 700",
		"",
	}, "\n")
	s, err := Parse(strings.NewReader(input), "stmt", "test")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Transactions) != 3 {
		t.Fatalf("transactions = %d, want 3", len(s.Transactions))
	}

	tx := s.Transactions[0]
	if tx.Format != "STATEMENT" || tx.Stmts != 3 || tx.StmtsNoRows != 2 || tx.Inserted != 2 {
		t.Errorf("txn 0: format=%s stmts=%d norows=%d ins=%d", tx.Format, tx.Stmts, tx.StmtsNoRows, tx.Inserted)
	}
	// No GTID event: the transaction starts with its BEGIN event at 100.
	if !tx.SizeKnown || tx.StartPos != 100 || tx.EndPos != 511 || tx.SizeBytes != 411 {
		t.Errorf("txn 0: pos %d..%d size=%d known=%v", tx.StartPos, tx.EndPos, tx.SizeBytes, tx.SizeKnown)
	}
	if got := strings.Join(tx.Tables, ","); got != "shop.audit,shop.items,shop.orders" {
		t.Errorf("txn 0 tables = %s", got)
	}
	if len(tx.Queries) != 3 || tx.Queries[0] != "INSERT INTO orders (id, note) VALUES\n  (1, 'a (b), c'),\n  (2, 'd')" {
		t.Errorf("txn 0 queries = %q", tx.Queries)
	}

	// Autocommitted DELETE: its own transaction, sized by its Query event.
	tx = s.Transactions[1]
	if tx.Format != "STATEMENT" || tx.Stmts != 1 || tx.StmtsNoRows != 1 || tx.RowsChanged() != 0 ||
		!tx.SizeKnown || tx.SizeBytes != 89 || strings.Join(tx.Tables, ",") != "shop.orders" {
		t.Errorf("txn 1: %+v", *tx)
	}
	tx = s.Transactions[2]
	if tx.Inserted != 1 || tx.StmtsNoRows != 0 {
		t.Errorf("txn 2 (REPLACE): %+v", *tx)
	}

	if s.QueryCounts["INSERT"] != 2 || s.QueryCounts["UPDATE"] != 1 ||
		s.QueryCounts["DELETE"] != 1 || s.QueryCounts["REPLACE"] != 1 {
		t.Errorf("query counts = %v", s.QueryCounts)
	}
	if s.TotalRows() != 3 || s.StmtsWithoutRows() != 3 {
		t.Errorf("total rows = %d, stmts w/o rows = %d", s.TotalRows(), s.StmtsWithoutRows())
	}
	stats := map[string][2]int{} // table -> {inserted, stmts}
	for _, ts := range s.Tables {
		stats[ts.Table] = [2]int{ts.Inserted, ts.Stmts}
	}
	want := map[string][2]int{
		"shop.orders": {3, 3},
		"shop.items":  {0, 1},
		"shop.audit":  {0, 1},
	}
	for k, w := range want {
		if stats[k] != w {
			t.Errorf("table %s = %v, want %v", k, stats[k], w)
		}
	}
}

// TestQueryTextCapped checks that huge statements are retained truncated,
// while their rows are still counted from the full text.
func TestQueryTextCapped(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("INSERT INTO big VALUES ")
	for i := 0; i < 5000; i++ {
		if i > 0 {
			sb.WriteString(",")
		}
		sb.WriteString("(1,'xxxxxxxxxxxxxxxxxxxx')")
	}
	stmt := sb.String()
	input := strings.Join([]string{
		"#260701 10:00:00 server id 1  end_log_pos 180 CRC32 0x1 \tQuery\tthread_id=1",
		"BEGIN",
		"/*!*/;",
		"# at 180",
		"#260701 10:00:00 server id 1  end_log_pos 300 CRC32 0x2 \tQuery\tthread_id=1",
		stmt,
		"/*!*/;",
		"# at 130000",
		"#260701 10:00:00 server id 1  end_log_pos 130031 CRC32 0x5 \tXid = 1",
		"COMMIT/*!*/;",
		"# at 130031",
		"",
	}, "\n")
	s, err := Parse(strings.NewReader(input), "big", "test")
	if err != nil {
		t.Fatal(err)
	}
	tx := s.Transactions[0]
	if tx.Inserted != 5000 {
		t.Errorf("inserted = %d, want 5000", tx.Inserted)
	}
	q := tx.Queries[0]
	if !strings.HasPrefix(q, stmt[:maxQueryText]) || !strings.HasSuffix(q, "[truncated: "+itoa(len(stmt))+" bytes total]") {
		t.Errorf("query not truncated as expected: len=%d tail=%q", len(q), q[len(q)-60:])
	}
}

// TestAdminAndIndexStatements: every GTID'd standalone statement gets an
// entry, and CREATE/DROP INDEX are attributed to the indexed table.
func TestAdminAndIndexStatements(t *testing.T) {
	input := strings.Join([]string{
		"# at 10",
		"#260701 10:00:00 server id 1  end_log_pos 50 CRC32 0x1 \tGTID 0-1-1 ddl",
		"# at 50",
		"#260701 10:00:00 server id 1  end_log_pos 90 CRC32 0x1 \tQuery\tthread_id=1",
		"use `sbtest`/*!*/;",
		"SET @@session.sql_mode=1411383296/*!*/;",
		"SET PASSWORD FOR 'root'@'localhost'='*6C38'",
		"/*!*/;",
		"# at 90",
		"#260701 10:00:00 server id 1  end_log_pos 120 CRC32 0x1 \tGTID 0-1-2 ddl",
		"# at 120",
		"#260701 10:00:00 server id 1  end_log_pos 160 CRC32 0x1 \tQuery\tthread_id=1",
		"flush privileges",
		"/*!*/;",
		"# at 160",
		"#260701 10:00:00 server id 1  end_log_pos 190 CRC32 0x1 \tGTID 0-1-3 ddl",
		"# at 190",
		"#260701 10:00:00 server id 1  end_log_pos 240 CRC32 0x1 \tQuery\tthread_id=1",
		"CREATE INDEX k_1 ON sbtest1(k)",
		"/*!*/;",
		"# at 240",
		"#260701 10:00:00 server id 1  end_log_pos 290 CRC32 0x1 \tGTID 0-1-4 ddl",
		"# at 290",
		"#260701 10:00:00 server id 1  end_log_pos 340 CRC32 0x1 \tQuery\tthread_id=1",
		"DROP INDEX IF EXISTS k_1 ON `other`.`sbtest2`",
		"/*!*/;",
		"# at 340",
		"",
	}, "\n")
	s, err := Parse(strings.NewReader(input), "adm", "test")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Transactions) != 4 {
		t.Fatalf("transactions = %d, want 4", len(s.Transactions))
	}
	want := []struct{ format, kind, table string }{
		{"DCL", "SET PASSWORD", ""},
		{"ADMIN", "FLUSH", ""},
		{"DDL", "CREATE", "sbtest.sbtest1"},
		{"DDL", "DROP", "other.sbtest2"},
	}
	for i, w := range want {
		tx := s.Transactions[i]
		if tx.Format != w.format || tx.DDLKind != w.kind || strings.Join(tx.Tables, ",") != w.table {
			t.Errorf("txn %d: format=%s kind=%s tables=%v, want %+v", i, tx.Format, tx.DDLKind, tx.Tables, w)
		}
		// Each entry spans its GTID event and its Query event.
		if want := []int64{80, 70, 80, 100}[i]; !tx.SizeKnown || tx.SizeBytes != want {
			t.Errorf("txn %d: size=%d known=%v, want %d", i, tx.SizeBytes, tx.SizeKnown, want)
		}
	}
}
