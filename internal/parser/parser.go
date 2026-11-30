// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Przemysław Malkowski
//
// This program is free software: you can redistribute it and/or modify it
// under the terms of the GNU General Public License as published by the Free
// Software Foundation, either version 3 of the License, or (at your option)
// any later version. See the LICENSE file for the full license text.

// Package parser turns the textual output of
//
//	mysqlbinlog --base64-output=DECODE-ROWS -v
//
// into a model.Summary. It is tolerant of both MySQL and MariaDB output and
// of ROW (FULL or MINIMAL image) and STATEMENT formats.
//
// The scanner works on the raw []byte of each line (never allocating a string
// per line) and recognises the common line shapes — row-image lines ("### ...")
// and event headers — by a cheap first-byte/prefix test, hand-parsing the
// fields. Strings are allocated only for values that are retained (table names,
// GTIDs, server version, current database). Regular expressions are reserved
// for rare lines (Format_description, MariaDB GTID, DDL statements).
package parser

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"io"
	"sort"
	"strings"
	"time"

	"binlogsum/internal/model"
)

// Reasonable upper bound for a single decoded line. Row events with wide
// columns can be large, so we give the scanner plenty of headroom.
const maxLineBytes = 16 * 1024 * 1024

// Only rare lines still use regexp: the Start (Format_description) event, the
// MariaDB GTID event, and DDL table extraction.
var (
	reStart     = mustMatch(`Start:\s+binlog v \d+, server v ([^\s,]+)`)
	reMariaGTID = mustMatch(`GTID\s+(\d+-\d+-\d+)`)
	reDDLTable  = mustMatch("(?i)\\b(?:TABLE|VIEW|INDEX)\\b(?:\\s+IF\\s+(?:NOT\\s+)?EXISTS)?\\s+`?(?:([\\w$]+)`?\\.`?)?([\\w$]+)")
	// TRUNCATE allows omitting the TABLE keyword ("TRUNCATE tbl"); used as a
	// fallback when reDDLTable finds no TABLE/VIEW/INDEX anchor.
	reTruncBare = mustMatch("(?i)^TRUNCATE\\s+`?(?:([\\w$]+)`?\\.`?)?([\\w$]+)")
	// CREATE/DROP INDEX name the table after ON ("CREATE INDEX k_1 ON t(k)");
	// tried before reDDLTable, which would otherwise pick the index name.
	reIndexOn = mustMatch("(?i)^(?:CREATE|DROP)\\s+(?:OR\\s+REPLACE\\s+)?(?:(?:ONLINE|OFFLINE|UNIQUE|FULLTEXT|SPATIAL)\\s+)*INDEX\\s+(?:IF\\s+(?:NOT\\s+)?EXISTS\\s+)?\\S+\\s+(?:USING\\s+\\w+\\s+)?ON\\s+`?(?:([\\w$]+)`?\\.`?)?([\\w$]+)")
	// Target table of a STATEMENT-format DML statement. For multi-table
	// UPDATE/DELETE the first named table is taken.
	reDMLTable = mustMatch("(?i)^(?:INSERT|REPLACE|UPDATE|DELETE)\\s+(?:(?:LOW_PRIORITY|DELAYED|HIGH_PRIORITY|QUICK|IGNORE)\\s+)*(?:(?:INTO|FROM)\\s+)?`?(?:([\\w$]+)`?\\.`?)?([\\w$]+)")
)

// maxQueryText caps the SQL text retained per statement. STATEMENT-format bulk
// inserts can be hundreds of KiB each; keeping them whole would bloat memory
// and the embedded web snapshot for no analytical gain.
const maxQueryText = 4096

// regexWindow bounds how much of a (possibly huge) statement line the anchored
// table-name regexes look at.
const regexWindow = 1024

// Fixed needles searched within event lines; declared once to avoid per-call
// []byte allocation.
var (
	nServerID  = []byte("server id ")
	nEndLogPos = []byte("end_log_pos ")
	nCRC32     = []byte("CRC32 ")
	nTableID   = []byte("table id ")
	nMappedTo  = []byte("mapped to number ")
)

// Parse reads decoded binlog text from r and returns the assembled summary.
// sourceName is recorded for display (e.g. a file name or "stdin").
func Parse(r io.Reader, sourceName, toolVersion string) (*model.Summary, error) {
	p := &parserState{
		sum: &model.Summary{
			ToolVersion: toolVersion,
			Source:      sourceName,
			ServerIDs:   map[int]int{},
			QueryCounts: map[string]int{},
			Flavor:      "MySQL",
		},
		tableMap:  map[int]string{},
		tableStat: map[string]*model.TableStat{},
	}

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), maxLineBytes)
	for sc.Scan() {
		p.line(sc.Bytes())
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	p.finish()
	return p.sum, nil
}

// txnState carries both the public transaction and parser-only bookkeeping.
type txnState struct {
	txn       *model.Transaction
	tables    map[string]bool // tables actually modified (from "### " row images)
	mapped    map[string]bool // every Table_map'd table (incl. FK-referenced)
	committed bool            // COMMIT/ROLLBACK/XA PREPARE seen; next "# at" closes it
	xa        bool            // opened by XA START
	curTable  string
}

type parserState struct {
	sum       *model.Summary
	tableMap  map[int]string
	tableStat map[string]*model.TableStat

	cur         *txnState
	pendingGTID string
	currentDB   string
	curServerID int
	curTime     time.Time
	curTimeOK   bool
	lastAt      int64
	// Row events of one statement are buffered by mysqlbinlog -v and their row
	// images printed after the last one (flagged STMT_END_F). rowEvGroup counts
	// the statement's row events not yet followed by any "### " line;
	// rowEvPending is set once its STMT_END_F event has been seen.
	rowEvGroup   int
	rowEvPending bool
	evAt         int64 // position of the event whose header was seen last
	gtidAt       int64 // position of the pending GTID event, or 0
	lastEndPos   int64 // last non-zero end_log_pos seen in an event header
	txnIndex     int

	gtidSeen []string
	xids     []int64

	tblKeyBuf []byte // reused scratch for building "db.tbl" keys

	inRowsQuery  bool   // collecting a Rows_query/Annotate_rows event's SQL lines
	annotate     bool   // the query being collected is MariaDB's Annotate_rows ("#Q> <sql>")
	rowsQueryBuf []byte // accumulates the current Rows_query text

	capTxn    *model.Transaction // txn the statement being captured belongs to, or nil
	capLogged bool               // the capture is server-logged DDL inside a transaction (DDLLogged)
	capBuf    []byte             // accumulates a multi-line statement (capped)
	capTotal  int                // full length of the captured statement
	capDML    string             // DML kind ("INSERT", ...) when capturing DML, else ""
	capTable  string             // target table of the DML statement
	capVals   valuesCounter      // counts VALUES tuples of an INSERT/REPLACE

	// sizeTxn is a standalone statement transaction (DDL/DCL/autocommitted DML)
	// whose size is bounded by the next "# at" marker.
	sizeTxn *model.Transaction
}

// line dispatches a single input line by its first byte. The ordering favours
// the most frequent line shapes in a row-formatted binlog. b is only valid for
// the duration of this call (it is the scanner's reused buffer).
func (p *parserState) line(b []byte) {
	if len(b) == 0 {
		return
	}
	// While collecting a Rows_query, its original SQL follows on one or more
	// "# <sql>" lines (MySQL) or "#Q> <sql>" lines (MariaDB Annotate_rows).
	// Consume those here; any other line shape ends the query and falls through
	// to normal handling. ("# at " is an event boundary, not query text, so it
	// is explicitly excluded.)
	if p.inRowsQuery {
		if p.annotate {
			if hasPrefix(b, "#Q>") {
				p.appendRowsQuery(b[3:])
				return
			}
		} else if len(b) >= 2 && b[0] == '#' && b[1] == ' ' && !hasPrefix(b, "# at ") {
			p.appendRowsQuery(stripHashSpace(b))
			return
		}
		p.endRowsQuery()
	}
	if b[0] == '#' {
		// An event boundary ends any statement still being captured (normally
		// the "/*!*/;" terminator already did).
		if p.capTxn != nil {
			p.finishStmtCapture()
		}
		// "### ..." — row-image pseudo-statements (by far the most common).
		if len(b) >= 3 && b[1] == '#' && b[2] == '#' {
			p.rowLine(b)
			return
		}
		// "# at N" — position marker / transaction boundary.
		if hasPrefix(b, "# at ") {
			pos := int64(atoiLeading(b[5:]))
			p.lastAt = pos
			if t := p.sizeTxn; t != nil {
				p.sizeTxn = nil
				t.EndPos = pos
				if t.StartPos > 0 && pos > t.StartPos {
					t.SizeBytes = pos - t.StartPos
					t.SizeKnown = true
				}
			}
			if p.cur != nil && p.cur.committed && p.cur.txn.EndPos == 0 {
				p.closeTxn(pos)
			}
			return
		}
		// "#YYMMDD HH:MM:SS server id ..." — an event header.
		if len(b) >= 2 && b[1] >= '0' && b[1] <= '9' {
			p.eventHeader(b)
			return
		}
		// Any other "# ..." comment line is ignored.
		return
	}
	p.payload(b)
}

// rowLine handles the "### ..." family. Only the three statement-introducing
// forms carry row counts; the "### SET/WHERE/@n=..." decoration is ignored.
// The table a row change is attributed to is read from the statement line
// itself ("### UPDATE `db`.`tbl`"), which is authoritative: a single
// transaction routinely touches many tables, and the line names the exact one.
func (p *parserState) rowLine(b []byte) {
	p.rowEvGroup, p.rowEvPending = 0, false
	switch {
	case hasPrefix(b, "### INSERT INTO"):
		p.sum.QueryCounts["INSERT"]++
		if p.cur != nil {
			p.cur.txn.Inserted++
			p.imageStat(b).Inserted++
		}
	case hasPrefix(b, "### UPDATE"):
		p.sum.QueryCounts["UPDATE"]++
		if p.cur != nil {
			p.cur.txn.Updated++
			p.imageStat(b).Updated++
		}
	case hasPrefix(b, "### DELETE FROM"):
		p.sum.QueryCounts["DELETE"]++
		if p.cur != nil {
			p.cur.txn.Deleted++
			p.imageStat(b).Deleted++
		}
	}
}

// imageStat returns the aggregate record for the table named on a row-image
// statement line, creating it on first use and recording it on the current
// transaction's table set. It falls back to the table-map-derived curTable when
// the line carries no parseable name (so unusual lines are still counted, under
// "(unknown)" at worst). The hot path performs no allocation for tables already
// seen: the "db.tbl" key is built in a reused buffer and looked up via the
// compiler's allocation-free map[string([]byte)] special case.
func (p *parserState) imageStat(b []byte) *model.TableStat {
	db, tbl, ok := imageTable(b)
	if !ok {
		// No parseable name on the line: fall back to the table-map-derived
		// curTable, and record it on the transaction's table set (the row-event
		// path no longer marks tables).
		if p.cur.curTable != "" {
			p.markTable(p.cur.curTable)
		}
		return p.stat(p.cur.curTable)
	}

	buf := p.tblKeyBuf[:0]
	if len(db) == 0 && p.currentDB != "" {
		buf = append(buf, p.currentDB...)
	} else {
		buf = append(buf, db...)
	}
	if len(buf) > 0 {
		buf = append(buf, '.')
	}
	buf = append(buf, tbl...)
	p.tblKeyBuf = buf

	s := p.tableStat[string(buf)] // allocation-free lookup
	if s == nil {
		key := string(buf) // allocate once, when the table is first seen
		s = &model.TableStat{Table: key}
		p.tableStat[key] = s
	}
	// Keep the transaction's table set consistent with what actually changed.
	if !p.cur.tables[string(buf)] {
		p.cur.tables[s.Table] = true
	}
	return s
}

// imageTable extracts the database and table from a row-image statement line
// such as "### UPDATE `db`.`tbl`" or "### INSERT INTO `tbl`". db is nil when the
// name is unqualified. It mirrors parseTableMap's backtick scanning and shares
// its limitation around identifiers containing escaped backticks (not produced
// for ordinary table names).
func imageTable(b []byte) (db, tbl []byte, ok bool) {
	a := bytes.IndexByte(b, '`')
	if a < 0 {
		return nil, nil, false
	}
	rel := bytes.IndexByte(b[a+1:], '`')
	if rel < 0 {
		return nil, nil, false
	}
	end1 := a + 1 + rel
	first := b[a+1 : end1]

	rest := b[end1+1:]
	if len(rest) > 0 && rest[0] == '.' {
		c := bytes.IndexByte(rest, '`')
		if c >= 0 {
			if r2 := bytes.IndexByte(rest[c+1:], '`'); r2 >= 0 {
				return first, rest[c+1 : c+1+r2], true // db, tbl
			}
		}
	}
	return nil, first, true // unqualified: table only
}

// appendRowsQuery adds a continuation line (already stripped of its "# " or
// "#Q>" marker) to the in-progress Rows_query, joining multiple lines with "\n".
func (p *parserState) appendRowsQuery(q []byte) {
	if len(q) > 0 && q[0] == ' ' && p.annotate {
		q = q[1:]
	}
	if len(p.rowsQueryBuf) > 0 {
		p.rowsQueryBuf = appendCapped(p.rowsQueryBuf, []byte{'\n'})
	}
	p.rowsQueryBuf = appendCapped(p.rowsQueryBuf, q)
}

// appendCapped appends b to buf without growing buf beyond maxQueryText.
func appendCapped(buf, b []byte) []byte {
	if room := maxQueryText - len(buf); room > 0 {
		if len(b) > room {
			b = b[:room]
		}
		buf = append(buf, b...)
	}
	return buf
}

// cappedText turns a captured statement into its retained form, noting the
// full size when it was cut at maxQueryText.
func cappedText(buf []byte, total int) string {
	if total <= len(buf) {
		return string(buf)
	}
	return string(buf) + "\n… [truncated: " + itoa(total) + " bytes total]"
}

// endRowsQuery finalises a collected Rows_query, attaching it to the current
// transaction (one entry per statement). It is safe to call when no query is
// being collected.
func (p *parserState) endRowsQuery() {
	if !p.inRowsQuery {
		return
	}
	p.inRowsQuery = false
	if len(p.rowsQueryBuf) == 0 {
		return
	}
	q := cappedText(p.rowsQueryBuf, len(p.rowsQueryBuf))
	p.rowsQueryBuf = p.rowsQueryBuf[:0]
	if p.cur != nil {
		p.cur.txn.Queries = append(p.cur.txn.Queries, q)
	}
}

// stripHashSpace drops a leading "# " (or just "#") from a comment line.
func stripHashSpace(b []byte) []byte {
	if len(b) > 0 && b[0] == '#' {
		b = b[1:]
	}
	if len(b) > 0 && b[0] == ' ' {
		b = b[1:]
	}
	return b
}

// eventHeader hand-scans a header line of the form:
//
//	#YYMMDD HH:MM:SS server id N  end_log_pos P [CRC32 0x..] <description>
//
// and then dispatches on the description prefix.
func (p *parserState) eventHeader(b []byte) {
	if len(b) < 8 {
		return
	}
	yymmdd := b[1:7]
	if !allDigits(yymmdd) {
		return // not actually an event header
	}
	p.sum.TotalEvents++
	p.evAt = p.lastAt
	if p.rowEvPending { // a whole statement's row events were printed without rows
		p.sum.UndecodedRowEvents += p.rowEvGroup
		p.rowEvGroup, p.rowEvPending = 0, false
	}

	rest := b[7:]
	i := 0
	for i < len(rest) && rest[i] == ' ' {
		i++
	}
	tStart := i
	for i < len(rest) && rest[i] != ' ' {
		i++
	}
	hms := rest[tStart:i]
	rem := rest[i:]

	if k := bytes.Index(rem, nEndLogPos); k >= 0 {
		if v := int64(atoiLeading(rem[k+len(nEndLogPos):])); v > 0 {
			p.lastEndPos = v
		}
	}
	sid := 0
	if k := bytes.Index(rem, nServerID); k >= 0 {
		sid = atoiLeading(rem[k+len(nServerID):])
	}
	p.sum.ServerIDs[sid]++
	p.curServerID = sid

	if t, ok := parseEventTime(yymmdd, hms); ok {
		p.curTime = t
		p.curTimeOK = true
		if !p.sum.HasTime {
			p.sum.FirstTime = t
			p.sum.HasTime = true
		}
		p.sum.LastTime = t
	}

	p.dispatchDesc(extractDesc(rem))
}

// dispatchDesc routes an event description to the right handler by its prefix,
// so a typical event runs at most one targeted parse instead of several
// regex probes.
func (p *parserState) dispatchDesc(desc []byte) {
	switch {
	case hasPrefix(desc, "Table_map:"):
		// Record the id -> table mapping. Do NOT add it to the modified-tables
		// set: since MySQL 9.7 (USE_SQL_FOREIGN_KEY_F) a transaction emits a
		// Table_map for every FK-referenced table even when no row in it changes.
		// The modified set is built from actual row images (see imageStat); the
		// full mapped set is kept separately so referenced-only tables can be
		// reported apart from updated ones.
		if full, num, ok := parseTableMap(desc); ok {
			p.tableMap[num] = full
			if p.cur != nil {
				p.cur.mapped[full] = true
			}
		}
	case hasPrefix(desc, "Write_rows"),
		hasPrefix(desc, "Update_rows"),
		hasPrefix(desc, "Delete_rows"):
		// curTable is only a fallback for row-image lines that carry no parseable
		// table name; the table set and per-table stats come from the "### " line.
		num := parseTableID(desc)
		p.rowEvGroup++
		if bytes.Contains(desc, []byte("STMT_END_F")) {
			p.rowEvPending = true
		}
		if p.cur != nil {
			p.cur.txn.Format = "ROW"
			p.cur.curTable = p.tableMap[num]
		}
	case hasPrefix(desc, "Rows_query"):
		// binlog_rows_query_log_events: the original SQL follows on the next
		// "# <sql>" line(s); line() collects it into the current transaction.
		p.inRowsQuery = true
		p.annotate = false
		p.rowsQueryBuf = p.rowsQueryBuf[:0]
	case hasPrefix(desc, "Annotate_rows:"):
		// MariaDB's equivalent (binlog_annotate_row_events, on by default): the
		// original SQL follows on "#Q> <sql>" line(s).
		p.inRowsQuery = true
		p.annotate = true
		p.rowsQueryBuf = p.rowsQueryBuf[:0]
	case hasPrefix(desc, "Xid ="):
		x := int64(atoiLeading(bytes.TrimSpace(desc[len("Xid ="):])))
		p.xids = append(p.xids, x)
		if p.cur != nil {
			p.cur.txn.Xid = x
		}
	case hasPrefix(desc, "Start:"):
		if m := reStart.FindSubmatch(desc); m != nil {
			p.sum.ServerVersion = string(m[1])
			if bytes.Contains(m[1], []byte("MariaDB")) {
				p.sum.Flavor = "MariaDB"
			}
		}
	case hasPrefix(desc, "GTID"), hasPrefix(desc, "Anonymous_GTID"):
		// A transaction's size is measured from its GTID event, which precedes
		// BEGIN (or the statement) and is part of the transaction in the binlog.
		p.gtidAt = p.evAt
		if !hasPrefix(desc, "GTID ") {
			return
		}
		// MariaDB GTID event: "GTID 0-100-45 ...". MySQL's GTID event uses a tab
		// ("GTID\t...") and is handled via the SET @@SESSION.GTID_NEXT line.
		if m := reMariaGTID.FindSubmatch(desc); m != nil {
			g := string(m[1])
			p.gtidSeen = append(p.gtidSeen, g)
			p.pendingGTID = g
			p.sum.Flavor = "MariaDB"
		}
	}
}

// payload handles non-"#" lines: SQL statements and session settings.
func (p *parserState) payload(b []byte) {
	// If a DDL/DCL statement is being captured, accumulate its text until the
	// "/*!*/;" terminator. (SET/use directives precede the statement, so they
	// never reach here mid-capture.)
	if p.capTxn != nil {
		if hasPrefix(b, "/*!*/;") {
			p.finishStmtCapture()
			return
		}
		p.appendStmtLine(b)
		return
	}

	switch b[0] {
	case 'S':
		// MariaDB's GTID event opens a transaction with "START TRANSACTION"
		// (recent mariadb-binlog) rather than the Query-event "BEGIN".
		if hasPrefix(b, "START TRANSACTION") {
			p.beginTxn()
			return
		}
		if hasPrefix(b, "SET @@SESSION.GTID_NEXT") {
			if v, ok := singleQuoted(b); ok && !equalFold(v, "AUTOMATIC") {
				g := string(v)
				p.pendingGTID = g
				p.gtidSeen = append(p.gtidSeen, g)
			}
		}
		// Session SET lines are preamble; only "SET PASSWORD" is a statement.
		if !(len(b) > 12 && equalFoldPrefix(b, "SET PASSWORD")) {
			return
		}
	case 'B':
		if hasPrefix(b, "BEGIN") {
			p.beginTxn()
		}
		return
	case 'C':
		if hasPrefix(b, "COMMIT") {
			p.commitTxn()
			return
		}
	case 'R':
		if hasPrefix(b, "ROLLBACK") {
			p.commitTxn()
			return
		}
	case 'X':
		if p.xaStatement(b) {
			return
		}
	case 'u', 'U':
		if hasPrefix(b, "use ") || hasPrefix(b, "USE ") {
			p.currentDB = extractUseDB(b)
			return
		}
	}

	// STATEMENT-format DML (INSERT/REPLACE/UPDATE/DELETE), normally inside a
	// BEGIN/START TRANSACTION .. COMMIT group; an autocommitted one outside a
	// group becomes its own transaction.
	if kw, ok := leadingKeyword(b, dmlKeywords); ok {
		p.sum.QueryCounts[kw]++
		var t *model.Transaction
		if p.cur != nil {
			t = p.cur.txn
		} else {
			t = p.addStmtTxn("", "STATEMENT", "")
		}
		p.startDMLCapture(t, kw, b)
		return
	}

	// Standalone statement (outside a BEGIN/COMMIT) — STATEMENT format. Reached
	// for a non-COMMIT 'C' (CREATE) or non-ROLLBACK 'R' (RENAME/REVOKE) too, via
	// fallthrough. DDL and DCL are each recorded as their own transaction and
	// have their original SQL captured.
	if p.cur != nil {
		// DDL inside a transaction: CREATE TABLE ... SELECT in ROW format is
		// logged as BEGIN, "CREATE TABLE ... START TRANSACTION", the copied rows
		// and COMMIT, all under one GTID.
		if _, ok := leadingDCL(b); ok {
			return
		}
		if kw, ok := leadingDDL(b); ok {
			p.sum.QueryCounts[kw]++
			t := p.cur.txn
			if table := p.recordDDLTable(b, kw); table != "" {
				p.cur.tables[table] = true
			}
			t.DDL++
			t.DDLKind = kw
			if t.Format == "STATEMENT" && t.Stmts == 0 {
				t.Format = "DDL" // becomes ROW once the copied rows arrive
			}
			p.startStmtCapture(t, b)
			p.capLogged = true
		}
		return
	}
	{
		if kw, ok := leadingDCL(b); ok {
			p.sum.QueryCounts[kw]++
			t := p.addStmtTxn(kw, "DCL", "")
			p.startStmtCapture(t, b)
		} else if kw, ok := leadingDDL(b); ok {
			p.sum.QueryCounts[kw]++
			table := p.recordDDLTable(b, kw)
			t := p.addStmtTxn(kw, "DDL", table)
			p.startStmtCapture(t, b)
		} else if kw, ok := leadingKeyword(b, adminKeywords); ok {
			p.sum.QueryCounts[kw]++
			t := p.addStmtTxn(kw, "ADMIN", "")
			p.startStmtCapture(t, b)
		}
	}
}

// dmlKeywords introduce STATEMENT-format row changes.
var dmlKeywords = []string{"INSERT", "REPLACE", "UPDATE", "DELETE"}

// startDMLCapture begins capturing a STATEMENT-format DML statement: its SQL,
// its target table, and (for INSERT/REPLACE) the number of VALUES tuples.
func (p *parserState) startDMLCapture(t *model.Transaction, kind string, firstLine []byte) {
	p.capDML = kind
	p.capTable = ""
	if m := reDMLTable.FindSubmatch(window(firstLine)); m != nil {
		p.capTable = p.qualify(m[1], m[2])
	}
	p.capVals = valuesCounter{}
	p.startStmtCapture(t, firstLine)
	if kind == "INSERT" || kind == "REPLACE" {
		p.capVals.feed(firstLine[len(kind):])
	}
}

// appendStmtLine adds a continuation line to the statement being captured.
func (p *parserState) appendStmtLine(b []byte) {
	p.capBuf = appendCapped(p.capBuf, []byte{'\n'})
	p.capBuf = appendCapped(p.capBuf, b)
	p.capTotal += 1 + len(b)
	if p.capDML == "INSERT" || p.capDML == "REPLACE" {
		p.capVals.feed([]byte{'\n'})
		p.capVals.feed(b)
	}
}

// finishDML attributes a completed STATEMENT-format DML statement to its
// transaction and table. Row counts are only added when the statement text
// determines them (INSERT/REPLACE ... VALUES); otherwise the statement is
// counted as one whose affected rows are unknown.
func (p *parserState) finishDML() {
	t := p.capTxn
	t.Stmts++
	var st *model.TableStat
	if p.capTable != "" {
		st = p.stat(p.capTable)
		st.Stmts++
		if !containsStr(t.Tables, p.capTable) {
			if p.cur != nil && p.cur.txn == t {
				p.cur.tables[p.capTable] = true
			} else {
				t.Tables = append(t.Tables, p.capTable)
			}
		}
	}
	n, ok := 0, false
	if p.capDML == "INSERT" || p.capDML == "REPLACE" {
		n, ok = p.capVals.result()
	}
	if !ok {
		t.StmtsNoRows++
		return
	}
	t.Inserted += n
	if st != nil {
		st.Inserted += n
	}
}

// qualify builds "db.tbl" from regex submatches, defaulting the database to
// the current one.
func (p *parserState) qualify(db, tbl []byte) string {
	d := string(db)
	if d == "" {
		d = p.currentDB
	}
	if d != "" {
		return d + "." + string(tbl)
	}
	return string(tbl)
}

func window(b []byte) []byte {
	if len(b) > regexWindow {
		return b[:regexWindow]
	}
	return b
}

func containsStr(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// addStmtTxn records a standalone statement (DDL or DCL) as its own transaction
// entry so it is visible (and sortable) alongside DML in the per-transaction
// views. In the binlog each such statement is auto-committed under its own GTID.
// class is "DDL", "DCL", "ADMIN" or "STATEMENT" (stored in Format); only DDL sets the DDL flag.
func (p *parserState) addStmtTxn(kind, class, table string) *model.Transaction {
	t := &model.Transaction{
		Index:    p.txnIndex,
		ServerID: p.curServerID,
		Format:   class,
		GTID:     p.pendingGTID,
		DDLKind:  kind,
		StartPos: p.txnStartPos(),
	}
	p.sizeTxn = t
	if class == "DDL" {
		t.DDL = 1
	}
	if p.curTimeOK {
		t.StartTime = p.curTime
		t.EndTime = p.curTime
	}
	if table != "" {
		t.Tables = []string{table}
	}
	p.txnIndex++
	p.pendingGTID = ""
	p.sum.Transactions = append(p.sum.Transactions, t)
	return t
}

// startStmtCapture begins accumulating a statement's SQL, seeded with its first
// line. Continuation lines are appended in payload until the "/*!*/;" terminator.
func (p *parserState) startStmtCapture(t *model.Transaction, firstLine []byte) {
	p.capTxn = t
	p.capBuf = appendCapped(p.capBuf[:0], firstLine)
	p.capTotal = len(firstLine)
}

// finishStmtCapture attaches the accumulated SQL to the statement transaction.
// Safe to call when no capture is active (e.g. at an event boundary or EOF).
func (p *parserState) finishStmtCapture() {
	if p.capTxn == nil {
		return
	}
	if p.capDML != "" {
		p.finishDML()
		p.capDML = ""
	}
	if len(p.capBuf) > 0 {
		if p.capLogged {
			p.capTxn.DDLLogged = cappedText(p.capBuf, p.capTotal)
		} else {
			p.capTxn.Queries = append(p.capTxn.Queries, cappedText(p.capBuf, p.capTotal))
		}
	}
	p.capLogged = false
	p.capBuf = p.capBuf[:0]
	p.capTotal = 0
	p.capTxn = nil
}

func (p *parserState) commitTxn() {
	if p.cur != nil {
		p.cur.committed = true
		if p.curTimeOK {
			p.cur.txn.EndTime = p.curTime
		}
	}
}

func (p *parserState) beginTxn() {
	ts := &txnState{
		txn: &model.Transaction{
			Index:    p.txnIndex,
			ServerID: p.curServerID,
			Format:   "STATEMENT",
			GTID:     p.pendingGTID,
			StartPos: p.txnStartPos(),
		},
		tables: map[string]bool{},
		mapped: map[string]bool{},
	}
	if p.curTimeOK {
		ts.txn.StartTime = p.curTime
		ts.txn.EndTime = p.curTime
	}
	p.txnIndex++
	p.pendingGTID = ""
	p.cur = ts
}

// txnStartPos is where the transaction now starting begins in the binlog: its
// GTID event when one precedes it, else the event that opens it (BEGIN or the
// statement itself). It consumes the pending GTID position.
func (p *parserState) txnStartPos() int64 {
	pos := p.evAt
	if p.gtidAt > 0 {
		pos = p.gtidAt
		p.gtidAt = 0
	}
	return pos
}

// xaStatement handles the XA statements of an XA transaction. The first phase
// (XA START .. XA END, XA PREPARE) is one GTID group holding the row changes;
// XA COMMIT / XA ROLLBACK of the prepared transaction follow later as their own
// group. "XA COMMIT ... ONE PHASE" ends the first group instead. It reports
// whether b was an XA statement.
func (p *parserState) xaStatement(b []byte) bool {
	kw, ok := leadingKeyword(b, xaKeywords)
	if !ok {
		return false
	}
	xid := formatXID(b[len(kw):])
	switch kw {
	case "XA START", "XA BEGIN":
		p.beginTxn()
		p.cur.xa = true
		p.cur.txn.XA = xid
		p.cur.txn.Format = "XA"
	case "XA END":
	case "XA PREPARE":
		if p.cur != nil && p.cur.xa {
			p.cur.txn.DDLKind = kw
			p.commitTxn()
		}
	case "XA COMMIT", "XA ROLLBACK":
		p.sum.QueryCounts[kw]++
		if p.cur != nil && p.cur.xa { // one-phase commit, or rollback before prepare
			p.cur.txn.DDLKind = kw
			p.commitTxn()
			return true
		}
		t := p.addStmtTxn(kw, "XA", "")
		t.XA = xid
		p.startStmtCapture(t, b)
	}
	return true
}

var xaKeywords = []string{"XA START", "XA BEGIN", "XA END", "XA PREPARE", "XA COMMIT", "XA ROLLBACK"}

// formatXID renders the xid of an XA statement as printed by mysqlbinlog
// (X'gtrid',X'bqual',formatID) readably: printable parts are shown as quoted
// text, others stay hex; the format ID is omitted when it is the default 1.
func formatXID(b []byte) string {
	s := string(b)
	// MariaDB prints the "/*!*/;" terminator on the XA START line itself.
	for _, cut := range []string{"/*", " ONE PHASE", ";"} {
		if i := strings.Index(s, cut); i >= 0 {
			s = s[:i]
		}
	}
	s = strings.TrimSpace(s)
	parts := strings.Split(s, ",")
	if len(parts) == 0 || s == "" {
		return ""
	}
	out := make([]string, 0, 3)
	for i, part := range parts {
		part = strings.TrimSpace(part)
		if i == 2 {
			if part != "1" {
				out = append(out, part)
			}
			break
		}
		if len(part) >= 3 && (part[0] == 'X' || part[0] == 'x') && part[1] == '\'' && part[len(part)-1] == '\'' {
			hexs := part[2 : len(part)-1]
			if i == 1 && hexs == "" {
				continue
			}
			if raw, err := hex.DecodeString(hexs); err == nil && printable(raw) {
				part = "'" + string(raw) + "'"
			}
		}
		out = append(out, part)
	}
	return strings.Join(out, ",")
}

func printable(b []byte) bool {
	for _, c := range b {
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	return len(b) > 0
}

func (p *parserState) closeTxn(pos int64) {
	t := p.cur.txn
	t.EndPos = pos
	if t.StartPos > 0 && pos > t.StartPos {
		t.SizeBytes = pos - t.StartPos
		t.SizeKnown = true
	}
	t.Tables = sortedKeys(p.cur.tables)
	t.TablesReferenced = referencedKeys(p.cur.mapped, p.cur.tables)
	p.sum.Transactions = append(p.sum.Transactions, t)
	p.cur = nil
}

// referencedKeys returns the sorted tables that were Table_map'd but not among
// the modified set (i.e. present only because of FK references).
func referencedKeys(mapped, modified map[string]bool) []string {
	if len(mapped) == 0 {
		return nil
	}
	out := make([]string, 0, len(mapped))
	for k := range mapped {
		if !modified[k] {
			out = append(out, k)
		}
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}

func (p *parserState) markTable(full string) {
	if p.cur != nil {
		p.cur.tables[full] = true
	}
}

// stat returns the aggregate record for a table, creating it on first use.
// An empty name (unmapped row event) is bucketed under "(unknown)".
func (p *parserState) stat(table string) *model.TableStat {
	if table == "" {
		table = "(unknown)"
	}
	s := p.tableStat[table]
	if s == nil {
		s = &model.TableStat{Table: table}
		p.tableStat[table] = s
	}
	return s
}

func (p *parserState) recordDDLTable(b []byte, kind string) string {
	w := window(b)
	var m [][]byte
	if kind == "CREATE" || kind == "DROP" {
		m = reIndexOn.FindSubmatch(w)
	}
	if m == nil {
		m = reDDLTable.FindSubmatch(w)
	}
	if m == nil && kind == "TRUNCATE" {
		m = reTruncBare.FindSubmatch(w)
	}
	if m == nil {
		return ""
	}
	name := p.qualify(m[1], m[2])
	p.stat(name).DDL++
	return name
}

func (p *parserState) finish() {
	// Flush anything still being collected at EOF before closing out.
	p.endRowsQuery()
	p.finishStmtCapture()
	p.sum.UndecodedRowEvents += p.rowEvGroup
	// A standalone statement that is the last event has no following "# at";
	// its header's end_log_pos bounds it instead.
	if t := p.sizeTxn; t != nil && p.lastEndPos > t.StartPos && t.StartPos > 0 {
		t.EndPos = p.lastEndPos
		t.SizeBytes = t.EndPos - t.StartPos
		t.SizeKnown = true
		p.sizeTxn = nil
	}
	// A committed transaction that ends the log has no following "# at"; the
	// end_log_pos of its last event (Xid / COMMIT) bounds it.
	if p.cur != nil && p.cur.committed && p.cur.txn.StartPos > 0 && p.lastEndPos > p.cur.txn.StartPos {
		p.closeTxn(p.lastEndPos)
	}
	// An unterminated transaction at EOF is still worth reporting.
	if p.cur != nil {
		if p.cur.txn.EndPos == 0 {
			p.cur.txn.EndPos = p.lastAt
		}
		p.cur.txn.Tables = sortedKeys(p.cur.tables)
		p.cur.txn.TablesReferenced = referencedKeys(p.cur.mapped, p.cur.tables)
		p.sum.Transactions = append(p.sum.Transactions, p.cur.txn)
		p.cur = nil
	}

	if len(p.xids) > 0 {
		p.sum.HasXid = true
		p.sum.XidMin, p.sum.XidMax = p.xids[0], p.xids[0]
		for _, x := range p.xids {
			if x < p.sum.XidMin {
				p.sum.XidMin = x
			}
			if x > p.sum.XidMax {
				p.sum.XidMax = x
			}
		}
	}
	if len(p.gtidSeen) > 0 {
		p.sum.GTIDFirst = p.gtidSeen[0]
		p.sum.GTIDLast = p.gtidSeen[len(p.gtidSeen)-1]
	}

	p.sum.Tables = make([]*model.TableStat, 0, len(p.tableStat))
	for _, s := range p.tableStat {
		p.sum.Tables = append(p.sum.Tables, s)
	}
	sort.Slice(p.sum.Tables, func(i, j int) bool {
		a, b := p.sum.Tables[i], p.sum.Tables[j]
		if a.RowsChanged() != b.RowsChanged() {
			return a.RowsChanged() > b.RowsChanged()
		}
		if a.Stmts != b.Stmts {
			return a.Stmts > b.Stmts
		}
		return a.Table < b.Table
	})
}

// ---- hand-scanning helpers (all operate on []byte, no allocations) ----

// extractDesc returns the event description that follows
// "... end_log_pos N [CRC32 0x..]" within rem. If the anchor is missing it
// returns rem with leading whitespace trimmed.
func extractDesc(rem []byte) []byte {
	k := bytes.Index(rem, nEndLogPos)
	if k < 0 {
		return bytes.TrimLeft(rem, " \t")
	}
	j := k + len(nEndLogPos)
	for j < len(rem) && rem[j] >= '0' && rem[j] <= '9' {
		j++
	}
	j = skipWS(rem, j)
	if hasPrefixBytes(rem[j:], nCRC32) {
		j += len(nCRC32)
		for j < len(rem) && rem[j] != ' ' && rem[j] != '\t' {
			j++
		}
		j = skipWS(rem, j)
	}
	return rem[j:]
}

func skipWS(s []byte, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return i
}

// parseTableMap extracts the "db.tbl" name and numeric id from a Table_map
// description: "Table_map: `db`.`tbl` mapped to number N". The returned name is
// a freshly allocated string (it is retained in the table map).
func parseTableMap(desc []byte) (name string, num int, ok bool) {
	a := bytes.IndexByte(desc, '`')
	if a < 0 {
		return "", 0, false
	}
	rel := bytes.IndexByte(desc[a+1:], '`')
	if rel < 0 {
		return "", 0, false
	}
	b := a + 1 + rel
	db := desc[a+1 : b]

	rel = bytes.IndexByte(desc[b+1:], '`')
	if rel < 0 {
		return "", 0, false
	}
	c := b + 1 + rel
	rel = bytes.IndexByte(desc[c+1:], '`')
	if rel < 0 {
		return "", 0, false
	}
	d := c + 1 + rel
	tbl := desc[c+1 : d]

	if k := bytes.Index(desc, nMappedTo); k >= 0 {
		num = atoiLeading(desc[k+len(nMappedTo):])
	}

	// Build "db.tbl" in one allocation.
	buf := make([]byte, 0, len(db)+1+len(tbl))
	buf = append(buf, db...)
	buf = append(buf, '.')
	buf = append(buf, tbl...)
	return string(buf), num, true
}

// parseTableID extracts N from "...: table id N ...".
func parseTableID(desc []byte) int {
	if k := bytes.Index(desc, nTableID); k >= 0 {
		return atoiLeading(desc[k+len(nTableID):])
	}
	return 0
}

// singleQuoted returns the contents of the first '...'-quoted span in b.
func singleQuoted(b []byte) ([]byte, bool) {
	a := bytes.IndexByte(b, '\'')
	if a < 0 {
		return nil, false
	}
	rel := bytes.IndexByte(b[a+1:], '\'')
	if rel < 0 {
		return nil, false
	}
	return b[a+1 : a+1+rel], true
}

// extractUseDB pulls the database name from a "use `db`/*!*/;" statement.
func extractUseDB(b []byte) string {
	s := b[4:] // drop "use "
	start := 0
	if len(s) > 0 && s[0] == '`' {
		start = 1
	}
	i := start
	for i < len(s) {
		switch s[i] {
		case '`', ';', '/', ' ', '\t', '\r':
			return string(s[start:i])
		}
		i++
	}
	return string(s[start:])
}

// ddlKeywords are upper-case for case-folded prefix matching.
var ddlKeywords = []string{"CREATE", "ALTER", "DROP", "TRUNCATE", "RENAME"}

// leadingDDL reports whether b begins with a DDL keyword (case-insensitive),
// returning the canonical upper-case keyword.
func leadingDDL(b []byte) (string, bool) {
	return leadingKeyword(b, ddlKeywords)
}

// dclKeywords are the data-control statements surfaced as their own entries:
// privileges and account management. They are checked before ddlKeywords, as
// "CREATE USER" etc. also begin with a DDL keyword. (MySQL 8+ logs
// SET PASSWORD as ALTER USER.)
var dclKeywords = []string{"GRANT", "REVOKE", "SET PASSWORD",
	"CREATE USER", "ALTER USER", "DROP USER", "RENAME USER",
	"CREATE OR REPLACE USER", "CREATE ROLE", "CREATE OR REPLACE ROLE", "DROP ROLE",
	"SET DEFAULT ROLE"}

// adminKeywords are maintenance statements that are binlogged (and get their
// own GTID) but change no rows; they are listed so every GTID is accounted for.
var adminKeywords = []string{"FLUSH", "ANALYZE", "OPTIMIZE", "REPAIR"}

// leadingDCL reports whether b begins with a DCL keyword (case-insensitive),
// returning the canonical upper-case keyword.
func leadingDCL(b []byte) (string, bool) {
	return leadingKeyword(b, dclKeywords)
}

// leadingKeyword reports whether b begins with one of the given upper-case
// keywords (case-insensitive), bounded by whitespace or end of line.
func leadingKeyword(b []byte, keywords []string) (string, bool) {
	for _, kw := range keywords {
		if len(b) >= len(kw) && equalFoldPrefix(b, kw) {
			if len(b) == len(kw) || b[len(kw)] == ' ' || b[len(kw)] == '\t' {
				return kw, true
			}
		}
	}
	return "", false
}

// ---- low-level byte helpers ----

// hasPrefix reports whether b starts with the ASCII string s, without
// allocating.
func hasPrefix(b []byte, s string) bool {
	if len(b) < len(s) {
		return false
	}
	for i := 0; i < len(s); i++ {
		if b[i] != s[i] {
			return false
		}
	}
	return true
}

func hasPrefixBytes(b, prefix []byte) bool {
	if len(b) < len(prefix) {
		return false
	}
	for i := 0; i < len(prefix); i++ {
		if b[i] != prefix[i] {
			return false
		}
	}
	return true
}

// equalFold compares b to the ASCII string s case-insensitively (full length).
func equalFold(b []byte, s string) bool {
	if len(b) != len(s) {
		return false
	}
	return equalFoldPrefix(b, s)
}

// equalFoldPrefix compares the first len(s) bytes of b to s, case-insensitively.
// s must be upper-case ASCII for the folding to be correct.
func equalFoldPrefix(b []byte, s string) bool {
	for i := 0; i < len(s); i++ {
		c := b[i]
		if c >= 'a' && c <= 'z' {
			c -= 32
		}
		if c != s[i] {
			return false
		}
	}
	return true
}

// parseEventTime builds a time directly from the binlog header fields, avoiding
// a per-event time.Parse. Two-digit years map to 2000-2099, as mysqlbinlog does.
func parseEventTime(yymmdd, hms []byte) (time.Time, bool) {
	if len(yymmdd) != 6 {
		return time.Time{}, false
	}
	yy := atoi2(yymmdd[0:2])
	mo := atoi2(yymmdd[2:4])
	dd := atoi2(yymmdd[4:6])
	h, mi, s, ok := parseHMS(hms)
	if !ok || mo < 1 || mo > 12 || dd < 1 || dd > 31 {
		return time.Time{}, false
	}
	return time.Date(2000+yy, time.Month(mo), dd, h, mi, s, 0, time.UTC), true
}

// parseHMS parses "H:MM:SS" or "HH:MM:SS".
func parseHMS(s []byte) (h, m, sec int, ok bool) {
	c1 := bytes.IndexByte(s, ':')
	if c1 < 0 {
		return 0, 0, 0, false
	}
	rel := bytes.IndexByte(s[c1+1:], ':')
	if rel < 0 {
		return 0, 0, 0, false
	}
	c2 := c1 + 1 + rel
	h = atoiLeading(s[:c1])
	m = atoiLeading(s[c1+1 : c2])
	sec = atoiLeading(s[c2+1:])
	return h, m, sec, true
}

// atoiLeading parses the leading run of ASCII digits in b (0 if none).
func atoiLeading(b []byte) int {
	n := 0
	for i := 0; i < len(b); i++ {
		c := b[i]
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// atoi2 parses exactly the first two ASCII digits of b.
func atoi2(b []byte) int {
	if len(b) < 2 {
		return atoiLeading(b)
	}
	return int(b[0]-'0')*10 + int(b[1]-'0')
}

func allDigits(b []byte) bool {
	for i := 0; i < len(b); i++ {
		if b[i] < '0' || b[i] > '9' {
			return false
		}
	}
	return len(b) > 0
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
