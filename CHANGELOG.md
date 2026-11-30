# Changelog

## 0.2.1

- Fix: recent MariaDB binlogs (verified with 11.4.14) were not decoded —
  `mariadb-binlog` opens transactions with `START TRANSACTION` instead of
  `BEGIN`, so every row change was dropped. Both forms are recognized now.
- MariaDB `Annotate_rows` events (`#Q> <sql>`) are captured as the original
  query, like MySQL `Rows_query` events (multi-line statements included).
- STATEMENT-format accounting: `INSERT` / `REPLACE` / `UPDATE` / `DELETE`
  statements are counted per type, attributed to their table (new `stmt`
  column) and transaction, and their SQL is captured. Rows are counted from
  `VALUES` tuples / `SET` where derivable; other statements are reported as
  having an unknown row count.
- Transaction size is measured for every transaction (STATEMENT, DDL, DCL),
  not only ROW-format ones; the summary label is now "txn size".
- `SET PASSWORD` (DCL) and `FLUSH` / `ANALYZE` / `OPTIMIZE` / `REPAIR` are
  recorded as their own entries, so every GTID maps to a transaction.
- Fix: `CREATE INDEX` / `DROP INDEX ... ON tbl` are attributed to the indexed
  table instead of the index name.
- Captured statement text is capped at 4 KiB, keeping snapshots small for
  bulk STATEMENT-format inserts.
- Web UI / snapshots: light and dark theme, following the system preference,
  with a header switch (remembered per browser).
- Text mode `--full`: lists every table and every transaction with the same
  detail as the web UI (GTID/Xid, timing, format and statement kind, size and
  positions, rows, updated/referenced tables, SQL).
- Input handling: with no `--file` and nothing piped in, print how to supply
  input and exit (instead of silently waiting on the terminal); empty input,
  input without any binlog events, and raw (undecoded) binary logs are
  reported as errors with a hint, instead of producing an empty report.
- Transactions and standalone statements that end the log (no trailing
  `# at`) are now sized from their last event's `end_log_pos`.
- Snapshots embed the summary gzip-compressed (base64), inflated in the
  browser with the built-in `DecompressionStream` — several times smaller for
  large binlogs; plain JSON is kept when that is smaller. Still stdlib-only
  and fully offline.
- Source is `gofmt`-clean.

## 0.2.0

- Fix: attribute each row change to the table named on its own
  `### INSERT/UPDATE/DELETE` line. The previous indirect lookup (row event
  `table id` → table map → current table) could misattribute or collapse a
  multi-table transaction onto a single table when MySQL reused table-map ids.
- Per-transaction tables are now split into **updated** (tables with actual row
  changes) and **referenced** (tables present only via foreign-key `Table_map`
  events, as emitted since MySQL 9.7 with `USE_SQL_FOREIGN_KEY_F`). Only updated
  tables count toward the most-updated summary; the table set no longer includes
  merely-referenced tables.
- Capture the original SQL of statements: row-based DML logged with
  `binlog_rows_query_log_events` (`Rows_query` events), plus DDL and DCL
  statements (multi-line statements included). Shown in the web UI transaction
  detail.
- Recognize DCL statements (`GRANT`, `REVOKE`): counted in the per-query-type
  tally and surfaced as their own transaction entries, alongside DDL.
- Web UI: transaction detail shows updated vs. referenced tables and the original
  query; the per-query-type list and stat boxes include GRANT / REVOKE.

## 0.1.0

Initial release.

- Parse decoded `mysqlbinlog --base64-output=DECODE-ROWS -v` output (ROW with
  FULL or MINIMAL row image, and STATEMENT format) from stdin or `--file`.
- Header summary: time frame, server flavor/version, per-`server_id` event
  counts, GTID range, Xid range, total events, per-query-type tally, and
  most-updated tables by rows changed.
- Per-transaction metadata: byte size, tables, rows ins/upd/del, DDL kind/table,
  timestamps. DDL statements appear as their own entries.
- Writes-over-time histogram (by rows changed and by transaction size).
- Three modes: styled `text` terminal report, interactive `web` UI, and
  self-contained `snapshot` HTML.
- Allocation-free `[]byte` scanner on the hot path for fast parsing of
  multi-GB logs.
