// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Przemysław Malkowski
//
// This program is free software: you can redistribute it and/or modify it
// under the terms of the GNU General Public License as published by the Free
// Software Foundation, either version 3 of the License, or (at your option)
// any later version. See the LICENSE file for the full license text.

package parser

import "strconv"

// valuesCounter counts the rows of a STATEMENT-format INSERT/REPLACE from its
// text, which is fed incrementally (a statement may span many lines, and bulk
// inserts can be hundreds of KiB). It recognises:
//
//	INSERT ... VALUES (..), (..)      -> number of tuples
//	INSERT ... VALUES ROW(..), ROW(..) (MySQL 8.0.19+)
//	INSERT ... SET a=1, b=2           -> 1
//
// INSERT ... SELECT / TABLE and anything unrecognised yield "unknown". It is
// quote-aware (', ", `, with backslash escapes inside ' and ") and only looks
// at parentheses and keywords at nesting depth 0, so string contents, column
// lists and function calls inside a tuple never count as rows. A trailing
// ON DUPLICATE KEY UPDATE clause ends the tuple list.
type valuesCounter struct {
	state int
	depth int
	quote byte // open quote character, 0 when outside a quoted span
	esc   bool // previous byte was a backslash inside ' or "
	word  [8]byte
	wlen  int // length of the current depth-0 word (-1: too long to matter)
	rows  int
}

const (
	vcHead    = iota // before VALUES/SET: scanning depth-0 keywords
	vcExpect         // after VALUES or ',': expecting a tuple
	vcTuple          // inside a tuple
	vcAfter          // after a tuple: expecting ',' or the end of the list
	vcDone           // row count settled
	vcUnknown        // row count cannot be derived
)

func (v *valuesCounter) feed(b []byte) {
	for i := 0; i < len(b); i++ {
		if v.state >= vcDone {
			return
		}
		c := b[i]
		if v.quote != 0 {
			switch {
			case v.esc:
				v.esc = false
			case c == '\\' && v.quote != '`':
				v.esc = true
			case c == v.quote:
				v.quote = 0
			}
			continue
		}
		if c == '\'' || c == '"' || c == '`' {
			v.endWord()
			v.quote = c
			if v.state == vcAfter || v.state == vcExpect {
				v.finishList()
			}
			continue
		}
		if c == '(' {
			v.endWord()
			if v.depth == 0 && v.state == vcExpect {
				v.state = vcTuple
			} else if v.depth == 0 && v.state == vcAfter {
				v.finishList()
				return
			}
			v.depth++
			continue
		}
		if c == ')' {
			v.endWord()
			if v.depth > 0 {
				v.depth--
			}
			if v.depth == 0 && v.state == vcTuple {
				v.rows++
				v.state = vcAfter
			}
			continue
		}
		if v.depth > 0 {
			continue
		}
		if isWordByte(c) {
			if v.wlen >= 0 {
				if v.wlen < len(v.word) {
					v.word[v.wlen] = upper(c)
					v.wlen++
				} else {
					v.wlen = -1
				}
			}
			continue
		}
		v.endWord()
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
		case c == ',' && v.state == vcAfter:
			v.state = vcExpect
		case v.state == vcAfter || v.state == vcExpect:
			v.finishList() // ';', '/', or anything else ends the list
		}
	}
}

// endWord processes a completed depth-0 word.
func (v *valuesCounter) endWord() {
	if v.wlen == 0 {
		return
	}
	w := ""
	if v.wlen > 0 {
		w = string(v.word[:v.wlen])
	}
	v.wlen = 0
	switch v.state {
	case vcHead:
		switch w {
		case "VALUES", "VALUE":
			v.state = vcExpect
		case "SET":
			v.rows = 1
			v.state = vcDone
		case "SELECT", "TABLE", "WITH":
			v.state = vcUnknown
		}
	case vcExpect:
		if w != "ROW" {
			v.finishList()
		}
	case vcAfter:
		v.finishList() // e.g. ON DUPLICATE KEY UPDATE, AS alias
	}
}

func (v *valuesCounter) finishList() {
	if v.rows > 0 {
		v.state = vcDone
	} else {
		v.state = vcUnknown
	}
}

// result returns the row count and whether it could be determined.
func (v *valuesCounter) result() (int, bool) {
	v.endWord()
	switch v.state {
	case vcDone:
		return v.rows, true
	case vcAfter, vcExpect:
		return v.rows, v.rows > 0
	}
	return 0, false
}

func isWordByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '$'
}

func upper(c byte) byte {
	if c >= 'a' && c <= 'z' {
		return c - 32
	}
	return c
}

func itoa(n int) string { return strconv.Itoa(n) }
