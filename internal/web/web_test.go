// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Przemysław Malkowski
//
// This program is free software: you can redistribute it and/or modify it
// under the terms of the GNU General Public License as published by the Free
// Software Foundation, either version 3 of the License, or (at your option)
// any later version. See the LICENSE file for the full license text.

package web

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"testing"

	"binlogsum/internal/model"
)

var reSnap = regexp.MustCompile(`const SNAPSHOT = (.*); /\*BINLOGSUM_SNAPSHOT\*/`)

// embedded extracts the SNAPSHOT expression and decodes it back to a summary,
// reporting whether it was gzip-encoded.
func embedded(t *testing.T, html []byte) (*model.Summary, bool) {
	t.Helper()
	m := reSnap.FindSubmatch(html)
	if m == nil {
		t.Fatal("SNAPSHOT marker not found")
	}
	raw := m[1]
	var wrap struct {
		GZ *string `json:"gz"`
	}
	gz := false
	if err := json.Unmarshal(raw, &wrap); err == nil && wrap.GZ != nil {
		gz = true
		z, err := base64.StdEncoding.DecodeString(*wrap.GZ)
		if err != nil {
			t.Fatal(err)
		}
		zr, err := gzip.NewReader(bytes.NewReader(z))
		if err != nil {
			t.Fatal(err)
		}
		if raw, err = io.ReadAll(zr); err != nil {
			t.Fatal(err)
		}
	}
	var s model.Summary
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return &s, gz
}

func TestSnapshotGzipRoundTrip(t *testing.T) {
	s := &model.Summary{ToolVersion: "t", Source: "x", Flavor: "MySQL", QueryCounts: map[string]int{"INSERT": 1}}
	for i := 0; i < 2000; i++ {
		s.Transactions = append(s.Transactions, &model.Transaction{
			Index: i, GTID: fmt.Sprintf("0-1-%d", i), Format: "ROW", Inserted: i % 7,
			Tables: []string{"db.orders"}, Queries: []string{"INSERT INTO orders VALUES (1) </script>"},
		})
	}
	html, err := BuildSnapshot(s)
	if err != nil {
		t.Fatal(err)
	}
	got, gz := embedded(t, html)
	if !gz {
		t.Fatal("large summary should be embedded gzip-compressed")
	}
	if len(got.Transactions) != 2000 || got.Transactions[1999].GTID != "0-1-1999" ||
		got.Transactions[5].Queries[0] != s.Transactions[5].Queries[0] {
		t.Errorf("round trip mismatch: %d txns", len(got.Transactions))
	}
	plain, _ := json.Marshal(s)
	if len(html) > len(plain)/3 {
		t.Errorf("snapshot %d bytes not much smaller than plain JSON %d", len(html), len(plain))
	}
	if bytes.Contains(html, []byte("</script>\"")) || strings.Count(string(html), "</script>") != 2 {
		t.Error("payload must not introduce </script>")
	}
}

func TestSnapshotTinyStaysPlain(t *testing.T) {
	// When base64(gzip) is not shorter than the JSON, the JSON is embedded as is.
	got, err := snapshotPayload([]byte(`{"source":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got != `{"source":"x"}` {
		t.Errorf("payload = %q, want the plain JSON", got)
	}
}
