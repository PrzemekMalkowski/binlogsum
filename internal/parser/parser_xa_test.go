// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Przemysław Malkowski
//
// This program is free software: you can redistribute it and/or modify it
// under the terms of the GNU General Public License as published by the Free
// Software Foundation, either version 3 of the License, or (at your option)
// any later version. See the LICENSE file for the full license text.

package parser

import (
	"os"
	"strings"
	"testing"
)

// TestMySQL2610XA parses real `mysqlbinlog --base64-output=DECODE-ROWS -vv`
// output from MySQL 26.10 covering XA transactions (two-phase commit, one-phase
// commit, rollback of a prepared transaction), CREATE TABLE ... SELECT, and
// account management. Every GTID must yield exactly one entry, and since the
// entries are contiguous their sizes must add up to the logged span.
func TestMySQL2610XA(t *testing.T) {
	f, err := os.Open("../../testdata/mysql-26.10-xa.decoded.log")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	s, err := Parse(f, "mysql-26.10-xa", "test")
	if err != nil {
		t.Fatal(err)
	}
	if s.ServerVersion != "26.10.0" {
		t.Errorf("server version = %q", s.ServerVersion)
	}

	want := []struct {
		gtid           int
		format, kind   string
		xa             string
		ins, upd, del  int
		start, end     int64
		tables, query0 string
	}{
		{641364, "DDL", "CREATE", "", 0, 0, 0, 198, 377, "", "CREATE DATABASE fx"},
		{641365, "DDL", "CREATE", "", 0, 0, 0, 377, 595, "fx.acct", "CREATE TABLE acct (id INT PRIMARY KEY, bal DECIMAL(10,2))"},
		{641366, "ROW", "", "", 2, 0, 0, 595, 955, "fx.acct", "INSERT INTO acct VALUES (1, 100.00), (2, 50.00)"},
		{641367, "ROW", "XA PREPARE", "'xfer-1'", 0, 2, 0, 955, 1627, "fx.acct", "UPDATE acct SET bal = bal - 10 WHERE id = 1"},
		{641368, "XA", "XA COMMIT", "'xfer-1'", 0, 0, 0, 1627, 1803, "", "XA COMMIT X'786665722d31',X'',1"},
		{641369, "ROW", "XA COMMIT", "'xfer-2','branch-b',7", 1, 0, 0, 1803, 2311, "fx.acct", "INSERT INTO acct VALUES (3, 1.00)"},
		{641370, "ROW", "XA PREPARE", "'xfer-3'", 0, 0, 1, 2311, 2775, "fx.acct", "DELETE FROM acct WHERE id = 3"},
		{641371, "XA", "XA ROLLBACK", "'xfer-3'", 0, 0, 0, 2775, 2953, "", "XA ROLLBACK X'786665722d33',X'',1"},
		{641372, "ROW", "CREATE", "", 3, 0, 0, 2953, 3497, "fx.acct_copy", "CREATE TABLE acct_copy AS SELECT * FROM acct"},
		{641373, "DCL", "CREATE USER", "", 0, 0, 0, 3497, 3810, "", "CREATE USER 'app'@'%'"},
		{641374, "DCL", "ALTER USER", "", 0, 0, 0, 3810, 4123, "", "ALTER USER 'app'@'%'"},
		{641375, "DCL", "CREATE ROLE", "", 0, 0, 0, 4123, 4305, "", "CREATE ROLE 'reader'"},
		{641376, "DCL", "GRANT", "", 0, 0, 0, 4305, 4524, "", "GRANT SELECT ON `fx`.* TO 'reader'@'%'"},
		{641377, "DCL", "RENAME USER", "", 0, 0, 0, 4524, 4721, "", "RENAME USER 'app'@'%' TO 'app2'@'%'"},
		{641378, "DCL", "DROP USER", "", 0, 0, 0, 4721, 4903, "", "DROP USER 'app2'@'%'"},
		{641379, "DCL", "DROP ROLE", "", 0, 0, 0, 4903, 5083, "", "DROP ROLE 'reader'"},
		{641380, "DDL", "DROP", "", 0, 0, 0, 5083, 5258, "", "DROP DATABASE fx"},
	}
	if len(s.Transactions) != len(want) {
		t.Fatalf("transactions = %d, want %d (one per GTID)", len(s.Transactions), len(want))
	}
	var total int64
	for i, w := range want {
		tx := s.Transactions[i]
		total += tx.SizeBytes
		if !strings.HasSuffix(tx.GTID, ":"+itoa(w.gtid)) {
			t.Errorf("txn %d: gtid = %s, want ...:%d", i, tx.GTID, w.gtid)
			continue
		}
		q0 := ""
		if len(tx.Queries) > 0 {
			q0 = tx.Queries[0]
		}
		if tx.Format != w.format || tx.DDLKind != w.kind || tx.XA != w.xa ||
			tx.Inserted != w.ins || tx.Updated != w.upd || tx.Deleted != w.del ||
			tx.StartPos != w.start || tx.EndPos != w.end || !tx.SizeKnown || tx.SizeBytes != w.end-w.start ||
			strings.Join(tx.Tables, ",") != w.tables || !strings.HasPrefix(q0, w.query0) {
			t.Errorf("gtid %d: got format=%s kind=%q xa=%q rows=%d/%d/%d pos %d..%d size=%d tables=%v q0=%q\n\twant %+v",
				w.gtid, tx.Format, tx.DDLKind, tx.XA, tx.Inserted, tx.Updated, tx.Deleted,
				tx.StartPos, tx.EndPos, tx.SizeBytes, tx.Tables, q0, w)
		}
	}
	// The transactions tile the log from the first GTID event to the end.
	if total != 5258-198 {
		t.Errorf("sum of transaction sizes = %d, want %d", total, 5258-198)
	}
	// CREATE TABLE ... SELECT: the statement as issued (Rows_query) is the
	// query; the CREATE TABLE the server generated and logged is kept apart.
	ctas := s.Transactions[8]
	if len(ctas.Queries) != 1 || !strings.HasPrefix(ctas.DDLLogged, "CREATE TABLE `acct_copy` (\n  `id` int NOT NULL,") ||
		!strings.HasSuffix(ctas.DDLLogged, ") START TRANSACTION") {
		t.Errorf("CTAS: queries=%q ddl_logged=%q", ctas.Queries, ctas.DDLLogged)
	}
	// The CTAS DDL is attributed to its table.
	for _, ts := range s.Tables {
		if ts.Table == "fx.acct_copy" && (ts.DDL != 1 || ts.Inserted != 3) {
			t.Errorf("fx.acct_copy: ddl=%d ins=%d, want 1 3", ts.DDL, ts.Inserted)
		}
	}
	for kw, n := range map[string]int{"XA COMMIT": 2, "XA ROLLBACK": 1, "CREATE USER": 1, "ALTER USER": 1, "CREATE": 3, "DROP": 1} {
		if s.QueryCounts[kw] != n {
			t.Errorf("query count %s = %d, want %d", kw, s.QueryCounts[kw], n)
		}
	}
}

func TestFormatXID(t *testing.T) {
	for in, want := range map[string]string{
		" X'786665722d31',X'',1":                           "'xfer-1'",
		" X'786665722d32',X'6272616e63682d62',7 ONE PHASE": "'xfer-2','branch-b',7",
		" X'00ff',X'',1":                                   "X'00ff'",
		" X'786665722d31',X'',1/*!*/;":                     "'xfer-1'", // MariaDB XA START line
	} {
		if got := formatXID([]byte(in)); got != want {
			t.Errorf("formatXID(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestUndecodedRowEvents: decoding without -v prints row event headers but no
// "### " row images; such events must be reported rather than silently
// counted as zero rows.
func TestUndecodedRowEvents(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/mysql-26.10-xa.decoded.log")
	if err != nil {
		t.Fatal(err)
	}
	s, err := Parse(strings.NewReader(string(raw)), "vv", "test")
	if err != nil {
		t.Fatal(err)
	}
	if s.UndecodedRowEvents != 0 {
		t.Errorf("decoded with -vv: undecoded row events = %d, want 0", s.UndecodedRowEvents)
	}

	var kept []string
	rowEvents := 0
	for _, ln := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(ln, "###") {
			continue
		}
		if strings.Contains(ln, "\tWrite_rows:") || strings.Contains(ln, "\tUpdate_rows:") || strings.Contains(ln, "\tDelete_rows:") {
			rowEvents++
		}
		kept = append(kept, ln)
	}
	s, err = Parse(strings.NewReader(strings.Join(kept, "\n")), "no-v", "test")
	if err != nil {
		t.Fatal(err)
	}
	if rowEvents == 0 || s.UndecodedRowEvents != rowEvents {
		t.Errorf("decoded without -v: undecoded row events = %d, want %d", s.UndecodedRowEvents, rowEvents)
	}
	if s.TotalRows() != 0 {
		t.Errorf("rows = %d, want 0", s.TotalRows())
	}
}

// TestRowEventsBufferedPerStatement: with -v, mysqlbinlog prints the row images
// of a statement's row events (e.g. a trigger's change plus the statement's own)
// together after the last one, flagged STMT_END_F; the earlier events of the
// group are not undecoded.
func TestRowEventsBufferedPerStatement(t *testing.T) {
	head := []string{
		"# at 100",
		"#261130 18:43:00 server id 1  end_log_pos 180 CRC32 0x1 \tQuery\tthread_id=1",
		"BEGIN",
		"/*!*/;",
		"# at 180",
		"#261130 18:43:00 server id 1  end_log_pos 240 CRC32 0x2 \tTable_map: `s`.`film_text` mapped to number 214",
		"# at 240",
		"#261130 18:43:00 server id 1  end_log_pos 300 CRC32 0x3 \tTable_map: `s`.`film` mapped to number 215",
		"# at 300",
		"#261130 18:43:00 server id 1  end_log_pos 400 CRC32 0x4 \tUpdate_rows: table id 214 flags: USE_SQL_FOREIGN_KEY_F",
		"# at 400",
		"#261130 18:43:00 server id 1  end_log_pos 500 CRC32 0x5 \tUpdate_rows: table id 215 flags: STMT_END_F USE_SQL_FOREIGN_KEY_F",
	}
	rows := []string{
		"### UPDATE `s`.`film`", "### WHERE", "###   @1=1", "### SET", "###   @1=1",
		"### UPDATE `s`.`film_text`", "### WHERE", "###   @1=1", "### SET", "###   @1=1",
	}
	tail := []string{
		"# at 500",
		"#261130 18:43:00 server id 1  end_log_pos 531 CRC32 0x6 \tXid = 9",
		"COMMIT/*!*/;",
		"# at 531",
		"",
	}
	for _, c := range []struct {
		name            string
		lines           []string
		undecoded, rows int
	}{
		{"-v", append(append(append([]string{}, head...), rows...), tail...), 0, 2},
		{"no -v", append(append([]string{}, head...), tail...), 2, 0},
	} {
		s, err := Parse(strings.NewReader(strings.Join(c.lines, "\n")), c.name, "test")
		if err != nil {
			t.Fatal(err)
		}
		if s.UndecodedRowEvents != c.undecoded || s.TotalRows() != c.rows {
			t.Errorf("%s: undecoded=%d rows=%d, want %d %d", c.name, s.UndecodedRowEvents, s.TotalRows(), c.undecoded, c.rows)
		}
	}
}
