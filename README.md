# 🐬 binlogsum 🦭

**A detailed summary tool for MySQL / MariaDB binary logs.**

`binlogsum` reads the decoded output of `mysqlbinlog` and produces a rich
summary of what a binary log actually contains — time frame, server flavor and
version, per-`server_id` event counts, GTID and Xid ranges, a tally per query
type, the most-updated tables, and per-transaction metadata — then renders a
*writes-over-time* histogram either as a styled terminal report or an
interactive web UI.

It is pure Go standard library: no third-party modules, builds offline, single
static binary.

<table>
  <tr>
    <td align="center"><img src="docs/screenshot.png" alt="screenshot" width="800" /></td>
  </tr>
</table>

> The image above is an example view of the web UI. For a **live, interactive
> example**, download [`docs/example-snapshot.html`](docs/example-snapshot.html)
> and open it in a browser — it is a self-contained snapshot produced by
> `binlogsum --mode snapshot` (drag on the histogram to zoom, click a row for
> details, sort the table columns).

## Why

`mysqlbinlog` decodes a binary log, but it doesn't tell you the shape of it:
how big each transaction is, which tables took the most writes, when the write
spikes happened, or what DDL ran. `binlogsum` answers those questions, which is
handy when investigating replication lag, bloated transactions, or "what on
earth happened to this server between 10:00 and 10:05".

## Install

```sh
git clone https://github.com/PrzemekMalkowski/binlogsum.git
cd binlogsum
go build -o binlogsum .
# optionally: go install .
```

Requires Go 1.21+.

## Usage

Feed it the decoded text from `mysqlbinlog`, via a pipe or `--file`:

```sh
# stream straight from mysqlbinlog
mysqlbinlog --base64-output=DECODE-ROWS -v mysql-bin.000123 | binlogsum

# or from a saved decoded file
mysqlbinlog --base64-output=DECODE-ROWS -v mysql-bin.000123 > decoded.log
binlogsum --file decoded.log
```

Works with **ROW** format (both `binlog_row_image=FULL` and `MINIMAL`), with
**STATEMENT** format, and with mixed logs; with MySQL's `mysqlbinlog` and
MariaDB's `mariadb-binlog` output alike (for MariaDB, decode with the
`mariadb-binlog` of the same major version).

> **Tip:** enable `binlog_rows_query_log_events` (MySQL) on the server to have
> the original SQL of each row-based statement recorded alongside the row
> images; `binlogsum` will then show it in the transaction detail. MariaDB's
> equivalent, `binlog_annotate_row_events`, is on by default.

### Modes

```sh
binlogsum --mode text                          # default; styled terminal report
binlogsum --mode web                           # interactive zoomable UI
binlogsum --mode snapshot --out report.html    # self-contained interactive HTML
```

- **text** — a one-shot colored report with a Unicode-block histogram. Add
  `--full` for the same level of detail as the web UI: every table, plus every
  transaction with its GTID/Xid, timing, format and statement kind, size and
  binlog positions, row counts, updated and referenced tables, and its SQL.
- **web** — serves an interactive UI: drag on the histogram to zoom to a time
  window, toggle rows vs size, click a transaction for full details (updated vs.
  referenced tables, and the original SQL when available), sort the
  per-table and per-transaction columns, and download a snapshot. Follows the
  system light/dark preference; the ☀/☾ button in the header switches theme
  (remembered per browser).
- **snapshot** — writes the entire interactive UI with the data embedded into a
  single HTML file (no server needed) — good for attaching an analysis to a
  ticket or sharing it. The default download name is derived from the source
  binlog name. The data is embedded gzip-compressed and unpacked by the
  browser itself (any current Chrome, Edge, Firefox or Safari).

### Options

```
-f, --file PATH     read decoded binlog from PATH (default: stdin)
-m, --mode MODE     output mode: text (default), web, or snapshot
    --addr ADDR     web mode listen address (default 127.0.0.1:8080)
-o, --out PATH      snapshot mode output file (default: stdout)
    --buckets N     histogram buckets in text mode (default 60)
    --top N         tables shown in the "most-updated" list (default 10)
    --full          text mode: list every table and every transaction with
                    its details (tables, rows, size, positions, SQL)
    --no-color      disable ANSI colors in text mode
-v, --version       print version and exit
-h, --help          show help
```

## Example summary report (text mode)

```
━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━
 binlogsum 0.2.1   source: stdin
━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━
  time frame       2026-06-22 23:12:01  →  2026-06-22 23:14:01  (2m 0s)
  server           MySQL 8.4.7-7
  events           199217 total
  transactions     6144
  server ids       20108 (199217 ev)
  gtid range       00020108-1111-1111-1111-111111111111:270183  →  00020108-1111-1111-1111-111111111111:276326
  xid range        5493  →  198600
  rows changed     116,957
  txn size         40.3 MiB

┃ events by type
  insert    █████████████··············· 37,764
  update    ████████████████████████████ 76,253
  delete    █··························· 2,940
  alter     █··························· 2

┃ most-updated tables
  table                      ins       upd       del      stmt       ddl
  sysbench.order_line7     3,750     4,329         0         0         0
  sysbench.order_line2     3,825     3,935         0         0         0
  sysbench.order_line8     3,738     3,688         0         0         0
  sysbench.order_line4     3,665     3,515         0         0         0
  sysbench.order_line5     3,403     3,721         0         0         0
  sysbench.order_line3     3,644     3,478         0         0         0
  sysbench.order_line6     3,592     3,530         0         0         0
  sysbench.order_line1     3,435     3,309         0         0         0
  sysbench.stock2              0     3,825         0         0         0
  sysbench.stock7              0     3,750         0         0         0
  sysbench.stock8              0     3,738         0         0         0
  sysbench.stock4              0     3,665         0         0         0
  sysbench.stock3              0     3,644         0         0         0
  sysbench.stock6              0     3,592         0         0         0
  sysbench.stock1              0     3,435         0         0         0
  sysbench.stock5              0     3,403         0         0         0
  sysbench.customer7           0       803         0         0         0
  sysbench.new_orders7       372         0       420         0         0
  sysbench.orders7           372       420         0         0         0
  sysbench.customer5           0       781         0         0         0

┃ writes over time
  rows      █▆██▁ ▁▄▄▄▄▁    ▃▄▄▄▄             ▃▄▄  ▁▄▄▃       ▃▄▄     peak 9,339
  size      ▇▅▇█▁ ▁▄▄▄▄▁    ▃▄▄▄▄             ▃▄▄   ▄▄▃       ▃▄▄     peak 3.4 MiB
       23:12:01                                            23:14:01
  60 buckets across the log window

```
## What it reports

Header / overview: time frame, server flavor and version, event count per
`server_id`, GTID range, Xid range, total events and a per-query-type tally
(INSERT / REPLACE / UPDATE / DELETE / CREATE / ALTER / DROP / TRUNCATE / RENAME,
the DCL statements GRANT / REVOKE / SET PASSWORD, and FLUSH / ANALYZE / OPTIMIZE /
REPAIR), and the most-updated tables sorted by rows changed. Row-based changes
count once per row image; STATEMENT-format DML counts once per statement.

Per transaction: byte size (delta between the `# at` position after
`BEGIN` / `START TRANSACTION` and after `COMMIT`; for a standalone statement, the
size of its event), the tables it modified and — separately — any tables it only
*referenced*, rows inserted/updated/deleted, statement kind and table, the
original SQL when available, and timestamps. DDL and DCL statements are surfaced
as their own entries so they are searchable in the web UI.

**Tables updated vs. referenced.** Since MySQL 9.7 (`USE_SQL_FOREIGN_KEY_F`) a
transaction emits a `Table_map` for every foreign-key-referenced table even when
no row in it changes. `binlogsum` attributes each row change to the table named
on its own `### INSERT/UPDATE/DELETE` line, so it lists only the tables that were
actually written under **tables updated**, and reports the merely-referenced ones
under **tables referenced** — a single-row write no longer looks like a
seven-table transaction.

**Original query.** With `binlog_rows_query_log_events` enabled, the original SQL
of each row-based statement (logged as a `Rows_query` event) is attached to its
transaction and shown in the web UI's transaction detail. DDL and DCL statements
(e.g. `ALTER`, `CREATE`, `GRANT`, `REVOKE`) carry their statement text the same
way.

**STATEMENT format.** A STATEMENT-format DML statement is attributed to its
target table and transaction (the `stmt` column) and its SQL is kept. Rows are
counted where the statement text determines them — `INSERT` / `REPLACE` with a
`VALUES` list (one row per tuple) or `SET` — while `UPDATE`, `DELETE` and
`INSERT ... SELECT` are reported as *statements with unknown row count*: the
binlog does not record how many rows they affected. Statement text kept for
display is capped at 4 KiB (rows are still counted from the full text).

## Build & test

```sh
go test ./...
go build -o binlogsum .
```

No third-party modules — it builds offline.

## License

`binlogsum` is licensed under the **GNU General Public License v3.0 or later**
(`GPL-3.0-or-later`). See [`LICENSE`](LICENSE) for details.

> The `LICENSE` file ships the standard GPLv3 notice; before publishing, drop in
> the full verbatim license text:
> `curl -fsSL -o LICENSE https://www.gnu.org/licenses/gpl-3.0.txt`
