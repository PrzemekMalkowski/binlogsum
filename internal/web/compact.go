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
	"regexp"
	"strconv"
	"strings"

	"binlogsum/internal/model"
)

// The UI receives the summary with its transaction list in a compact columnar
// form ("txv") instead of an array of objects. A busy binlog has hundreds of
// thousands of transactions whose objects repeat the same keys, GTID source,
// timestamps and table names; as columns, with repeated strings moved into
// dictionaries and monotonic numbers delta-encoded, the JSON is ~7x smaller
// and compresses ~6x better, and the browser parses it far faster.
// decodeTxv in index.html rebuilds the transaction objects.
//
// Columns (all of length n; a column whose values are all zero is omitted):
//
//	ix   index - row number
//	gs   1 + index into dict.gsrc (GTID text before its trailing number), 0 = no GTID
//	gn   GTID trailing number, delta from the previous row's
//	xid  Xid, delta from the previous non-null one; null = none
//	sid  index into dict.sid (server ids)
//	sp   start_pos - previous row's end_pos
//	ln   end_pos - start_pos
//	fmt  index into dict.fmt (format)
//	t0   start time (unix seconds), delta from the previous non-null one; null = none
//	dt   end time - start time (seconds)
//	ins, upd, del, ddl, st (stmts), snr (stmts_no_rows)
//	kind 1 + index into dict.kind (ddl_kind), 0 = none
//	xa   XA xid text, "" = none
//	tb   1 + index into dict.tset (tables), 0 = none
//	tr   same for tables_referenced
//	q    queries, null = none
//	dl   ddl_logged, "" = none
//
// size_bytes is ln when the size is known; unk lists the rows whose size is
// not known, and szx maps row -> size_bytes for the rare row where a known
// size differs from end_pos - start_pos.
type txv struct {
	V    int            `json:"v"`
	N    int            `json:"n"`
	Dict txvDict        `json:"dict"`
	Cols map[string]any `json:"cols"`
	Unk  []int          `json:"unk,omitempty"`
	Szx  map[int]int64  `json:"szx,omitempty"`
}

type txvDict struct {
	Gsrc []string `json:"gsrc"`
	Sid  []int    `json:"sid"`
	Fmt  []string `json:"fmt"`
	Kind []string `json:"kind"`
	Tbl  []string `json:"tbl"`
	Tset [][]int  `json:"tset"` // table sets as indexes into tbl
}

// wireSummary is the summary as sent to the UI: every field as is, except the
// transaction list, which is replaced by txv.
type wireSummary struct {
	*model.Summary
	Transactions []*model.Transaction `json:"transactions,omitempty"` // shadows the embedded field; left nil
	Txv          *txv                 `json:"txv"`
}

var reGTIDNum = regexp.MustCompile(`^(.*?)([0-9]+)$`)

// marshalUI returns the summary JSON in the form the UI loads.
func marshalUI(s *model.Summary) ([]byte, error) {
	return json.Marshal(wireSummary{Summary: s, Txv: buildTxv(s.Transactions)})
}

func buildTxv(ts []*model.Transaction) *txv {
	n := len(ts)
	v := &txv{V: 1, N: n}
	d := &v.Dict
	dictIdx := func(list *[]string, m map[string]int, k string) int {
		i, ok := m[k]
		if !ok {
			i = len(*list)
			*list = append(*list, k)
			m[k] = i
		}
		return i
	}
	gsrcM, fmtM, kindM, tblM, tsetM := map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}
	sidM := map[int]int{}
	tset := func(tables []string) int64 {
		if len(tables) == 0 {
			return 0
		}
		key := strings.Join(tables, "\x00")
		if i, ok := tsetM[key]; ok {
			return int64(i + 1)
		}
		set := make([]int, len(tables))
		for j, t := range tables {
			set[j] = dictIdx(&d.Tbl, tblM, t)
		}
		tsetM[key] = len(d.Tset)
		d.Tset = append(d.Tset, set)
		return int64(len(d.Tset))
	}

	ints := func() []int64 { return make([]int64, n) }
	ix, gs, gn, sid, sp, ln, fm, dt := ints(), ints(), ints(), ints(), ints(), ints(), ints(), ints()
	ins, upd, del, ddl, st, snr, kind, tb, tr := ints(), ints(), ints(), ints(), ints(), ints(), ints(), ints(), ints()
	xid := make([]*int64, n)
	t0 := make([]*int64, n)
	xa := make([]string, n)
	dl := make([]string, n)
	q := make([][]string, n)
	var prevEnd, prevGN, prevXid, prevT0 int64

	for i, t := range ts {
		ix[i] = int64(t.Index - i)
		if t.GTID != "" {
			if m := reGTIDNum.FindStringSubmatch(t.GTID); m != nil {
				num, err := strconv.ParseInt(m[2], 10, 64)
				if err == nil {
					gs[i] = int64(1 + dictIdx(&d.Gsrc, gsrcM, m[1]))
					gn[i] = num - prevGN
					prevGN = num
				}
			}
			if gs[i] == 0 { // no trailing number: keep the whole text as the source
				gs[i] = int64(1 + dictIdx(&d.Gsrc, gsrcM, t.GTID+"\x00"))
			}
		}
		if t.Xid != 0 {
			x := t.Xid - prevXid
			xid[i] = &x
			prevXid = t.Xid
		}
		si, ok := sidM[t.ServerID]
		if !ok {
			si = len(d.Sid)
			d.Sid = append(d.Sid, t.ServerID)
			sidM[t.ServerID] = si
		}
		sid[i] = int64(si)
		sp[i] = t.StartPos - prevEnd
		ln[i] = t.EndPos - t.StartPos
		prevEnd = t.EndPos
		if !t.SizeKnown {
			v.Unk = append(v.Unk, i)
		} else if t.SizeBytes != ln[i] {
			if v.Szx == nil {
				v.Szx = map[int]int64{}
			}
			v.Szx[i] = t.SizeBytes
		}
		fm[i] = int64(dictIdx(&d.Fmt, fmtM, t.Format))
		if !t.StartTime.IsZero() {
			sec := t.StartTime.Unix()
			x := sec - prevT0
			t0[i] = &x
			prevT0 = sec
			if !t.EndTime.IsZero() {
				dt[i] = t.EndTime.Unix() - sec
			}
		}
		ins[i], upd[i], del[i] = int64(t.Inserted), int64(t.Updated), int64(t.Deleted)
		ddl[i], st[i], snr[i] = int64(t.DDL), int64(t.Stmts), int64(t.StmtsNoRows)
		if t.DDLKind != "" {
			kind[i] = int64(1 + dictIdx(&d.Kind, kindM, t.DDLKind))
		}
		xa[i] = t.XA
		dl[i] = t.DDLLogged
		tb[i] = tset(t.Tables)
		tr[i] = tset(t.TablesReferenced)
		if len(t.Queries) > 0 {
			q[i] = t.Queries
		}
	}

	v.Cols = map[string]any{}
	putInts := func(name string, c []int64) {
		for _, x := range c {
			if x != 0 {
				v.Cols[name] = c
				return
			}
		}
	}
	putPtrs := func(name string, c []*int64) {
		for _, x := range c {
			if x != nil {
				v.Cols[name] = c
				return
			}
		}
	}
	for name, c := range map[string][]int64{"ix": ix, "gs": gs, "gn": gn, "sid": sid, "sp": sp, "ln": ln,
		"fmt": fm, "dt": dt, "ins": ins, "upd": upd, "del": del, "ddl": ddl, "st": st, "snr": snr,
		"kind": kind, "tb": tb, "tr": tr} {
		putInts(name, c)
	}
	putPtrs("xid", xid)
	putPtrs("t0", t0)
	for name, c := range map[string][]string{"xa": xa, "dl": dl} {
		for _, x := range c {
			if x != "" {
				v.Cols[name] = c
				break
			}
		}
	}
	for _, x := range q {
		if x != nil {
			v.Cols["q"] = q
			break
		}
	}
	// Dictionaries are emitted as [] rather than null when empty.
	for _, l := range []*[]string{&d.Gsrc, &d.Fmt, &d.Kind, &d.Tbl} {
		if *l == nil {
			*l = []string{}
		}
	}
	if d.Sid == nil {
		d.Sid = []int{}
	}
	if d.Tset == nil {
		d.Tset = [][]int{}
	}
	return v
}
