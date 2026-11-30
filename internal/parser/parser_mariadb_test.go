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

// TestMariaDB114 parses real `mariadb-binlog --base64-output=DECODE-ROWS -v`
// output from MariaDB 11.4.14, where the GTID event opens a transaction with
// "START TRANSACTION" (not "BEGIN") and the original SQL is carried by
// Annotate_rows events as "#Q> <sql>" lines.
func TestMariaDB114(t *testing.T) {
	f, err := os.Open("../../testdata/mariadb-11.4.decoded.log")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	s, err := Parse(f, "mariadb-11.4", "test")
	if err != nil {
		t.Fatal(err)
	}

	if s.Flavor != "MariaDB" || !strings.HasPrefix(s.ServerVersion, "11.4.14") {
		t.Errorf("flavor/version = %q/%q", s.Flavor, s.ServerVersion)
	}
	if s.GTIDFirst != "0-100-1" || s.GTIDLast != "0-100-12" {
		t.Errorf("gtid range = %s..%s", s.GTIDFirst, s.GTIDLast)
	}
	// 11 row images + 1 row from the STATEMENT-format INSERT (GTID 0-100-8).
	if got := s.TotalRows(); got != 12 {
		t.Errorf("rows changed = %d, want 12", got)
	}
	if len(s.Transactions) != 12 {
		t.Fatalf("transactions = %d, want 12", len(s.Transactions))
	}

	byGTID := map[string]int{}
	for i, tx := range s.Transactions {
		byGTID[tx.GTID] = i
	}
	// GTID 0-100-5: INSERT into c + UPDATE of p, two annotated statements.
	tx := s.Transactions[byGTID["0-100-5"]]
	if tx.Format != "ROW" || tx.Inserted != 2 || tx.Updated != 1 {
		t.Errorf("0-100-5: format=%s ins=%d upd=%d", tx.Format, tx.Inserted, tx.Updated)
	}
	// From its GTID event (# at 1125) to the end of its Xid event.
	if tx.StartPos != 1125 || tx.EndPos != 1492 || !tx.SizeKnown || tx.SizeBytes != 367 {
		t.Errorf("0-100-5: pos %d..%d size=%d known=%v", tx.StartPos, tx.EndPos, tx.SizeBytes, tx.SizeKnown)
	}
	if tx.Xid != 11 {
		t.Errorf("0-100-5: xid = %d, want 11", tx.Xid)
	}
	wantQ := []string{"INSERT INTO c VALUES (1,1),(2,2)", "UPDATE p SET v='z' WHERE id=3"}
	if strings.Join(tx.Queries, "|") != strings.Join(wantQ, "|") {
		t.Errorf("0-100-5: queries = %q, want %q", tx.Queries, wantQ)
	}
	if strings.Join(tx.Tables, ",") != "t1.c,t1.p" {
		t.Errorf("0-100-5: tables = %v", tx.Tables)
	}

	// GTID 0-100-8: a STATEMENT-format INSERT inside START TRANSACTION..COMMIT.
	tx = s.Transactions[byGTID["0-100-8"]]
	if tx.Format != "STATEMENT" || tx.Stmts != 1 || tx.StmtsNoRows != 0 || tx.Inserted != 1 ||
		strings.Join(tx.Tables, ",") != "t1.p" || !tx.SizeKnown || tx.SizeBytes != 2096-1929 {
		t.Errorf("0-100-8: %+v", *tx)
	}

	// A DDL entry spans its GTID event and its Query event
	// (CREATE TABLE m: GTID at 2096, Query ending at 2249).
	if tx := s.Transactions[byGTID["0-100-9"]]; !tx.SizeKnown || tx.SizeBytes != 2249-2096 {
		t.Errorf("0-100-9: size %d known=%v", tx.SizeBytes, tx.SizeKnown)
	}

	// GTID 0-100-10: non-transactional (MyISAM) insert ended by a Query "COMMIT".
	tx = s.Transactions[byGTID["0-100-10"]]
	if tx.Inserted != 2 || tx.EndPos != 2498 {
		t.Errorf("0-100-10: ins=%d end=%d", tx.Inserted, tx.EndPos)
	}

	// DDL / DCL still recorded as their own entries.
	// The last event: no "# at" follows, so its end_log_pos bounds it.
	if tx := s.Transactions[byGTID["0-100-12"]]; tx.DDLKind != "ALTER" || !tx.SizeKnown ||
		tx.EndPos != 2817 || tx.SizeBytes != 2817-2671 {
		t.Errorf("0-100-12: kind=%q pos %d..%d size=%d known=%v", tx.DDLKind, tx.StartPos, tx.EndPos, tx.SizeBytes, tx.SizeKnown)
	}
	if tx := s.Transactions[byGTID["0-100-11"]]; tx.Format != "DCL" {
		t.Errorf("0-100-11: format = %q", tx.Format)
	}
}

// TestMariaDBAnnotateMultiline checks that a multi-line Annotate_rows query is
// reassembled with its original line breaks and indentation.
func TestMariaDBAnnotateMultiline(t *testing.T) {
	input := strings.Join([]string{
		"# at 385",
		"#261130 11:38:21 server id 100  end_log_pos 427 CRC32 0x41f1ccf3 \tGTID 0-100-13 trans",
		"/*M!100001 SET @@session.gtid_seq_no=13*//*!*/;",
		"START TRANSACTION",
		"/*!*/;",
		"# at 427",
		"# at 480",
		"#261130 11:38:21 server id 100  end_log_pos 0 CRC32 0xe0f246f0 \tAnnotate_rows:",
		"#Q> INSERT INTO c",
		"#Q>   VALUES (5,",
		"#Q>  1)",
		"#261130 11:38:21 server id 100  end_log_pos 0 CRC32 0x6ecc440c \tTable_map: `t1`.`c` mapped to number 22",
		"# at 523",
		"#261130 11:38:21 server id 100  end_log_pos 0 CRC32 0x5f1246e1 \tWrite_rows: table id 22 flags: STMT_END_F",
		"### INSERT INTO `t1`.`c`",
		"### SET",
		"###   @1=5",
		"###   @2=1",
		"# Number of rows: 1",
		"# at 565",
		"#261130 11:38:21 server id 100  end_log_pos 596 CRC32 0xb8032d96 \tXid = 27",
		"COMMIT/*!*/;",
		"# at 596",
		"",
	}, "\n")
	s, err := Parse(strings.NewReader(input), "ml", "test")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Transactions) != 1 {
		t.Fatalf("transactions = %d, want 1", len(s.Transactions))
	}
	tx := s.Transactions[0]
	want := "INSERT INTO c\n  VALUES (5,\n 1)"
	if len(tx.Queries) != 1 || tx.Queries[0] != want {
		t.Errorf("queries = %q, want [%q]", tx.Queries, want)
	}
	if tx.GTID != "0-100-13" || tx.Inserted != 1 || tx.SizeBytes != 596-385 {
		t.Errorf("gtid=%s ins=%d size=%d", tx.GTID, tx.Inserted, tx.SizeBytes)
	}

	// Same log ending right after COMMIT (no trailing "# at"): the Xid event's
	// end_log_pos must still bound the transaction.
	s, err = Parse(strings.NewReader(strings.TrimSuffix(input, "# at 596\n")), "ml", "test")
	if err != nil {
		t.Fatal(err)
	}
	if tx := s.Transactions[0]; !tx.SizeKnown || tx.EndPos != 596 || tx.SizeBytes != 596-385 {
		t.Errorf("at EOF: pos %d..%d size=%d known=%v", tx.StartPos, tx.EndPos, tx.SizeBytes, tx.SizeKnown)
	}
}
