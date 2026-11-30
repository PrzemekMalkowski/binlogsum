// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Przemysław Malkowski
//
// This program is free software: you can redistribute it and/or modify it
// under the terms of the GNU General Public License as published by the Free
// Software Foundation, either version 3 of the License, or (at your option)
// any later version. See the LICENSE file for the full license text.

package web

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"binlogsum/internal/model"
)

// decodeWire parses UI JSON (as produced by marshalUI) back into a Summary,
// rebuilding the transactions from txv the same way decodeTxv in index.html
// does.
func decodeWire(t *testing.T, data []byte) *model.Summary {
	t.Helper()
	var w struct {
		model.Summary
		Txv *struct {
			V, N int
			Dict struct {
				Gsrc, Fmt, Kind, Tbl []string
				Sid                  []int
				Tset                 [][]int
			}
			Cols map[string]json.RawMessage
			Unk  []int
			Szx  map[string]int64
		} `json:"txv"`
	}
	if err := json.Unmarshal(data, &w); err != nil {
		t.Fatal(err)
	}
	s := w.Summary
	if w.Txv == nil {
		return &s
	}
	v := w.Txv
	ints := func(k string) []int64 {
		var c []int64
		if raw, ok := v.Cols[k]; ok {
			if err := json.Unmarshal(raw, &c); err != nil {
				t.Fatalf("col %s: %v", k, err)
			}
		}
		return c
	}
	ptrs := func(k string) []*int64 {
		var c []*int64
		if raw, ok := v.Cols[k]; ok {
			json.Unmarshal(raw, &c)
		}
		return c
	}
	at := func(c []int64, i int) int64 {
		if c == nil {
			return 0
		}
		return c[i]
	}
	ix, gs, gn, sid, sp, ln, fm, dt := ints("ix"), ints("gs"), ints("gn"), ints("sid"), ints("sp"), ints("ln"), ints("fmt"), ints("dt")
	ins, upd, del, ddl, st, snr, kind, tb, tr := ints("ins"), ints("upd"), ints("del"), ints("ddl"), ints("st"), ints("snr"), ints("kind"), ints("tb"), ints("tr")
	xid, t0 := ptrs("xid"), ptrs("t0")
	var xa, dl []string
	var q [][]string
	if raw, ok := v.Cols["xa"]; ok {
		json.Unmarshal(raw, &xa)
	}
	if raw, ok := v.Cols["dl"]; ok {
		json.Unmarshal(raw, &dl)
	}
	if raw, ok := v.Cols["q"]; ok {
		json.Unmarshal(raw, &q)
	}
	unk := map[int]bool{}
	for _, i := range v.Unk {
		unk[i] = true
	}
	tset := func(k int64) []string {
		if k == 0 {
			return nil
		}
		var out []string
		for _, j := range v.Dict.Tset[k-1] {
			out = append(out, v.Dict.Tbl[j])
		}
		return out
	}
	var end, g, x, tt int64
	s.Transactions = nil
	for i := 0; i < v.N; i++ {
		tx := &model.Transaction{Index: i + int(at(ix, i))}
		tx.StartPos = end + at(sp, i)
		end = tx.StartPos + at(ln, i)
		tx.EndPos = end
		if k := at(gs, i); k > 0 {
			src := v.Dict.Gsrc[k-1]
			if strings.HasSuffix(src, "\x00") {
				tx.GTID = strings.TrimSuffix(src, "\x00")
			} else {
				g += at(gn, i)
				tx.GTID = fmt.Sprint(src, g)
			}
		}
		if xid != nil && xid[i] != nil {
			x += *xid[i]
			tx.Xid = x
		}
		tx.ServerID = v.Dict.Sid[at(sid, i)]
		tx.SizeKnown = !unk[i]
		if tx.SizeKnown {
			tx.SizeBytes = tx.EndPos - tx.StartPos
			if o, ok := v.Szx[fmt.Sprint(i)]; ok {
				tx.SizeBytes = o
			}
		}
		tx.Format = v.Dict.Fmt[at(fm, i)]
		if t0 != nil && t0[i] != nil {
			tt += *t0[i]
			tx.StartTime = time.Unix(tt, 0).UTC()
			tx.EndTime = time.Unix(tt+at(dt, i), 0).UTC()
		}
		tx.Inserted, tx.Updated, tx.Deleted = int(at(ins, i)), int(at(upd, i)), int(at(del, i))
		tx.DDL, tx.Stmts, tx.StmtsNoRows = int(at(ddl, i)), int(at(st, i)), int(at(snr, i))
		if k := at(kind, i); k > 0 {
			tx.DDLKind = v.Dict.Kind[k-1]
		}
		if xa != nil {
			tx.XA = xa[i]
		}
		if dl != nil {
			tx.DDLLogged = dl[i]
		}
		tx.Tables, tx.TablesReferenced = tset(at(tb, i)), tset(at(tr, i))
		if q != nil {
			tx.Queries = q[i]
		}
		s.Transactions = append(s.Transactions, tx)
	}
	return &s
}

// TestCompactRoundTrip: every transaction field survives the columnar form,
// including the irregular cases.
func TestCompactRoundTrip(t *testing.T) {
	base := time.Date(2026, 11, 30, 18, 42, 59, 0, time.UTC)
	uuid := "c80bbb6a-ecec-11f1-8dc0-b674b5ea9f72:"
	s := &model.Summary{ToolVersion: "t", Source: "x", Flavor: "MySQL",
		QueryCounts: map[string]int{"INSERT": 3}, ServerIDs: map[int]int{1: 5, 2: 1},
		Tables: []*model.TableStat{{Table: "db.a", Inserted: 3}}}
	pos := int64(198)
	add := func(tx *model.Transaction) {
		tx.Index = len(s.Transactions)
		if tx.StartPos == 0 {
			tx.StartPos = pos
		}
		if tx.EndPos == 0 {
			tx.EndPos = tx.StartPos + 300
		}
		pos = tx.EndPos
		if tx.SizeKnown && tx.SizeBytes == 0 {
			tx.SizeBytes = tx.EndPos - tx.StartPos
		}
		s.Transactions = append(s.Transactions, tx)
	}
	add(&model.Transaction{GTID: uuid + "1", Xid: 100, ServerID: 1, SizeKnown: true, Format: "ROW",
		StartTime: base, EndTime: base.Add(2 * time.Second), Inserted: 2, Tables: []string{"db.a"},
		TablesReferenced: []string{"db.parent"}, Queries: []string{"INSERT INTO a VALUES (1),(2)"}})
	add(&model.Transaction{GTID: uuid + "2", ServerID: 1, SizeKnown: true, Format: "ROW", DDL: 1, Inserted: 3,
		DDLKind: "CREATE", StartTime: base, EndTime: base, Tables: []string{"db.a"},
		Queries:   []string{"CREATE TABLE a AS SELECT * FROM b"},
		DDLLogged: "CREATE TABLE `a` (\n  `id` int NOT NULL\n) START TRANSACTION"})
	add(&model.Transaction{GTID: uuid + "3", ServerID: 1, SizeKnown: true, Format: "ROW", DDLKind: "XA PREPARE",
		XA: "'xfer-1'", StartTime: base.Add(time.Second), EndTime: base.Add(time.Second), Updated: 1,
		Tables: []string{"db.a", "db.b"}})
	add(&model.Transaction{GTID: "0-100-7", Xid: 90, ServerID: 2, SizeKnown: true, SizeBytes: 123, // size != end-start
		Format: "STATEMENT", Stmts: 2, StmtsNoRows: 1, Inserted: 1, StartTime: base.Add(3 * time.Second),
		EndTime: base.Add(3 * time.Second)})
	add(&model.Transaction{ServerID: 1, Format: "ROW", Deleted: 4})                          // no GTID, no time, size unknown
	add(&model.Transaction{GTID: "anonymous", ServerID: 1, SizeKnown: true, Format: "ADMIN", // GTID without a number
		StartTime: base.Add(-5 * time.Second), EndTime: base.Add(-5 * time.Second), StartPos: pos + 50})
	// Index out of row order (a transaction closed after a later-started statement).
	s.Transactions[1].Index, s.Transactions[2].Index = 2, 1

	data, err := marshalUI(s)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"transactions"`) {
		t.Error("UI JSON should carry txv instead of the transactions array")
	}
	got := decodeWire(t, data)
	norm := func(ts []*model.Transaction) {
		for _, tx := range ts {
			if len(tx.Tables) == 0 {
				tx.Tables = nil
			}
			if len(tx.TablesReferenced) == 0 {
				tx.TablesReferenced = nil
			}
			if len(tx.Queries) == 0 {
				tx.Queries = nil
			}
		}
	}
	norm(s.Transactions)
	norm(got.Transactions)
	if len(got.Transactions) != len(s.Transactions) {
		t.Fatalf("transactions = %d, want %d", len(got.Transactions), len(s.Transactions))
	}
	for i := range s.Transactions {
		if !reflect.DeepEqual(got.Transactions[i], s.Transactions[i]) {
			t.Errorf("txn %d:\n got  %+v\n want %+v", i, *got.Transactions[i], *s.Transactions[i])
		}
	}
	if got.ToolVersion != "t" || got.QueryCounts["INSERT"] != 3 || len(got.Tables) != 1 || got.ServerIDs[2] != 1 {
		t.Errorf("summary fields not preserved: %+v", got)
	}
}
