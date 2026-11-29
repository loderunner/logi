# logi plan

logi is a terminal UI for JSONL logs: Kibana as `htop`. It reads a file or
stdin, keeps reading as input grows, and shows three panes:

1. A bar chart of log volume over time.
2. A filter expression.
3. A scrollable table of log lines.

Main use cases:

- `kubectl logs -f <pod> | logi`
- `logi app.log` on a log file that hasn't rotated yet (usually under
  100 MB), and `logi -f app.log` to keep following it

Supported, but not optimized: files up to 4 GB.

## Decisions

### Stack

- Go 1.27. Use the standard library's `encoding/json/v2`,
  `encoding/json/jsontext`, `uuid` and `testing/synctest`.
- `charm.land/bubbletea/v2`, `charm.land/bubbles/v2`,
  `charm.land/lipgloss/v2`.
  - The table is our own, not `bubbles/table`. That one holds every row in a
    slice, stops its cursor silently at the first and last rows, always draws
    a header, and doesn't sanitize. We query only the rows on screen.
    bubbles is for the filter's text input.
- `github.com/duckdb/duckdb-go/v2`, which needs cgo. Building needs a C
  toolchain.
- `github.com/spf13/viper` and `github.com/spf13/pflag` for configuration.
- golangci-lint v2, with the config copied from hodor-shield. The default
  `forbidigo` rules ban `fmt.Print*`, which would corrupt the TUI.
- Conventions: the `loderunner:go-conventions` skill. Packages are organized
  vertically by feature.

### Storage: DuckDB in memory

A benchmark on a 1 GiB, 3M-line file compared the two candidates, using
the same ingest path for both:

| | SQLite (`modernc`, expression indexes, FTS5) | DuckDB (in memory, `VARCHAR` columns) |
|---|---|---|
| Catch-up ingest | 20s + 2m10s index build | 51s, no indexes |
| Filter (count, page, histogram) | 0.1ms – 6.4s | 2 – 11ms, ~80ms for free text |
| Live insert after catch-up | 5k rows/s | 31–50k rows/s |
| Peak RSS | 1.6 GiB | 1.2 GiB |

- The DuckDB database is in memory. `memory_limit` comes from
  `--memory-limit` (default `1GB`). Data over the limit spills to a private
  temp directory, which logi removes on exit. On startup, logi removes temp
  directories left behind by crashed runs. There is no database file.
- Schema: `logs(id BIGINT, ts BIGINT, raw VARCHAR, vals VARCHAR, <one
  VARCHAR column per field>)`.
  - `ts` is Unix nanoseconds.
  - `raw` is the original line.
  - `vals` is all values joined with spaces, for free-text search. Field
    names are never searched, except inside an array, which `vals` has as
    compact JSON text. A string contributes its words only: every run of
    spaces and unprintable characters, such as tabs and newlines, is one
    space, and punctuation stays. A number or boolean contributes its literal text.
  - When a field first appears, logi adds its column with `ALTER TABLE`.
  - Field columns have generated names (`k1`, `k2`, …), and `logstore` keeps
    the field-to-column map. DuckDB identifiers are case-insensitive, and `id`,
    `ts`, `raw` and `vals` are taken, so fields such as `ID`, `raw`, or `Level`
    next to `level` would collide. Callers pass fields. Only `logstore` sees
    column names. A field becomes visible to queries after its `ALTER TABLE`
    commits.
  - Value text: a string is its decoded text, and a number or boolean is its
    literal text. A `null` and an empty object have no value, so they have no
    column. An array is compact JSON text. With duplicate names, the last one
    wins.
  - A VARCHAR that isn't valid UTF-8 would silently become `NULL`, so
    `logstore` replaces invalid bytes with U+FFFD.
- Every field column is `VARCHAR`, so a field can't change type between lines.
  Numeric comparisons compile to `TRY_CAST(col AS DOUBLE)`, which the
  benchmark measured as fast as typed columns. An exact match compiles to
  `COALESCE(col, '') = ?`, which a later benchmark measured as fast as
  `col = ?`.
- No indexes. Columnar scans are fast enough at this scale.
- Nothing persists between runs except preferences (see
  [Configuration](#configuration)).

### Input

- A file argument is read from the start to EOF, like stdin. With `-f`, logi
  then follows the file for appended lines, like `tail -f`. logi ignores
  rotation and truncation. `-f` without a file is an error, because stdin is
  always read to its end.
- Stdin is read with plain blocking reads until EOF. The status bar then
  shows `EOF`.
- Following a file (`-f`) waits for writes with fsnotify, watching that one
  file.
  The reader adds the watch before its first read, so a write between the
  last read and the wait isn't missed. At EOF it blocks until a `Write`
  event arrives, then reads again. Other events are ignored: rotation and
  truncation are out of scope. A read on a regular file returns EOF at once
  instead of blocking until more data arrives, so the reader can't just
  call `Read` in a loop.
- Each line is parsed with `jsontext.Decoder`, with `AllowInvalidUTF8(true)`
  and `AllowDuplicateNames(true)`, because real logs break both rules.
- Nested objects flatten to dotted fields (`http.status`). Arrays are kept as
  JSON text.
- A line that isn't JSON becomes a row with a single `_raw` field. So does a
  JSON value that isn't an object, and an object followed by anything but
  whitespace. Such a line never has partial fields, and its `vals` is the
  line.
- Timestamps:
  - The time field is detected among `time`, `ts`, `timestamp` and
    `@timestamp`, in that priority. A line's fields match without regard to
    case. An exact-case match wins, and among fields that differ only in case,
    the smallest one wins, so that the result doesn't depend on map
    iteration. A dotted field such as `log.time` doesn't match.
  - `--time-field` (`LOGI_TIME_FIELD`, or `time-field` in the config file)
    names the field instead. It is the exact field as flattened, so it is
    case-sensitive and may be dotted, such as `log.time`. The candidates
    above aren't tried: a line without that field, or with a value that doesn't
    parse, has no time field, whatever else it has.
  - Detection locks once. The first line with a candidate field whose value
    parses fixes that exact field as the time field for the rest of the run.
    After that only that field is read, and the other candidates are ignored. A
    candidate whose value doesn't parse doesn't lock. The same holds for the
    field that `--time-field` names.
  - Formats are RFC 3339 with any fractional precision, and numeric epochs,
    as a JSON number or a numeric string, integer or fractional. The unit of
    an epoch is guessed from its magnitude: under 1e11 is seconds, under 1e14
    milliseconds, and anything else nanoseconds. Microseconds aren't
    supported. Integers are parsed exactly, so nanoseconds survive.
  - A time outside what Unix nanoseconds can hold, the years 1678 to 2262, is
    unusable, so a strange value falls back instead of failing a write.
  - A row without a usable time sorts by `id` among its neighbours, because
    rows order by `(ts, id)`:
    - After detection, a row whose time field is missing or doesn't parse
      takes the previous row's `ts` exactly.
    - Before detection, a row gets its arrival time, never earlier than the
      previous row's `ts`.
    - When the time field is first detected on row N, with N > 1, one
      `UPDATE` sets `ts` on every row before N to row N's time, so they sort
      just before it. There is no restamp when N is 1.
- The catch-up speed (~60k rows/s) is accepted. Rows appear within ~70ms.
  For file input, the status bar shows the percentage loaded so far. After
  the progress, it shows `following` or `paused` (see [UI](#ui)).

### Concurrency

- **Reader goroutine.** Reads lines from the file or stdin, blocking on
  stdin and waiting for file writes when following a file with `-f`. Sends
  lines on a
  channel.
- **Ingest goroutine.** The only writer. It parses lines, adds columns for
  new fields, and appends rows with the DuckDB Appender. It flushes every 10k
  rows or 100ms, whichever comes first. After each flush it sends
  `Ingested{rows, newFields, timeField}` to the bubbletea program.
  - When the time field is detected after the first row, it flushes and runs
    the one-time `UPDATE` that restamps the earlier rows.
  - The Appender's column set is fixed, so on new fields it flushes, closes
    the Appender, runs `ALTER TABLE`, and reopens it.
- **bubbletea loop.** Never blocks on the database. Each query (table
  window, histogram, counts) runs as a `tea.Cmd` on its own connection from
  the pool. Starting a new query cancels the previous one of the same kind
  through its context, and late results are dropped by generation number.
  Each pane runs the queries for what it shows, and the root model routes
  their results back to it. The histogram is refreshed at most twice per second while ingest runs.
- The table only queries the rows on screen, with keyset pagination on the
  cursor `(ts, id)`.

### Filter language (KQL subset)

| Syntax | Meaning |
|---|---|
| `field:value` | Exact match, case-sensitive. |
| `field:~value` | Exact match, case-insensitive. |
| `field:val*`, `field:*val`, `field:*val*` | Prefix, suffix or substring match. Wildcards only at the front and/or back. |
| `field>N`, `field>=N`, `field<N`, `field<=N` | Numeric comparison. |
| `word` | Free-text search: case-insensitive substring match over all values. |
| `AND`, `OR`, `NOT`, `( … )` | Boolean logic. Adjacent terms are combined with `AND`. |

- The filter applies when you press Enter. Parse errors appear inline under
  the filter.
- The time range isn't part of KQL. It comes from the histogram window and
  is combined with the filter (AND).
- `kql` parses the text straight into a `logstore.Filter`, a tree of
  immutable values, with no separate AST. `logstore` renders the filter as a
  `WHERE` fragment with bound parameters and quoted generated column names, on
  every query, so a field that appears later starts matching. Only `logstore`
  writes SQL or sees column names.
- Grammar decisions:
  - A value is bare, up to whitespace, or double-quoted with `\"` and `\\`
    escapes. A field name can be quoted too.
  - The field is the exact, case-sensitive flattened name, which may be dotted,
    such as `http.method`.
  - There are no spaces around `:`.
  - A row with no value for a field counts as `""`, as the table shows it, so
    `field:""` matches rows where the field is missing, `null` or an empty
    string.
  - A field not seen yet matches nothing, until it appears.
  - An empty filter shows every row.
  - On a parse error, the last good filter stays applied.
  - A new filter keeps the view anchored on its `(ts, id)`. When fewer matches
    than a page sit at or below the anchor, the page is short, and moving
    newer reaches the newer matches.

### UI

- **Table**
  - A header row shows the column names, cut with `…` to the column width.
  - Sorted by `(ts, id)`, newest at the top by default. The timestamp
    header shows `▼` or `▲`.
  - The header row is a focus stop. Enter on it flips newest at the top or
    the bottom. Timestamp is the only sort key, so the header has no column
    cursor.
  - One row is selected, in reverse video. Enter opens it in the detail pane.
    When the table doesn't have focus, the selected row stays highlighted, but
    faint, so you can see where Tab will bring you back.
  - `↑`/`↓` move the selection one row. The view scrolls one row only when the
    selection would leave the screen, as in `htop`. `↑` leaves the table (see
    Focus) only when the selection is the newest row there is. While paused,
    newer rows can be above the screen, and `↑` scrolls to them.
  - Paging scrolls the view by one page, which is the height of the table, and
    keeps the selection on the same screen line. When the view can't scroll a
    whole page, it scrolls as far as it can, and the selection moves the rest
    of the page, stopping on the first or last row. At the oldest end, the
    selection is on the bottom line under a full page. The paging keys are
    PgUp/PgDn and Shift+`↑`/`↓`, because MacBook keyboards have no PgUp/PgDn
    keys. Shift is the one the key hints show.
  - Home selects the newest row and resumes following. End selects the oldest
    row. On macOS, Cmd+`↑`/`↓` reach logi as Home/End.
  - The table follows new rows at startup, with the newest row selected on the
    top line, and the status bar shows `following`. Moving the selection off
    the newest row pauses following, and the status bar shows `paused`. Only
    Home resumes it: moving back to the newest row with `↑` or paging keeps
    the table paused, and new rows arrive above the screen. Focus moving in
    and out of the table doesn't change it.
  - The view is anchored on the selected row's `(ts, id)` and its screen line,
    so late lines don't shift what you're reading. A line that arrives late
    with an old time pushes the rows above the selection up when it lands
    there, and the top row can leave the screen. When it lands below, it
    pushes only the rows below the selection down.
  - When the filter changes, the selection keeps its row if the row still
    matches, and otherwise its screen line, limited to the rows there are.
- **Default columns.** Every known field except `_raw` and the time field. The
  timestamp comes first, then a level-like field and a message-like field when
  detected, then every other field in the order it first appeared. When `_raw`
  is the only known field, or the time field is the only field, it's the only
  column after the timestamp.
  - The time field's text is still a stored field, with a column like any other
    field. Only the default layout hides it, because it repeats the timestamp.
    The picker can show it later.
  - Fields match without regard to case, in priority order. Level: `level`,
    `lvl`, `severity`, `loglevel`, `log_level`, `levelname`. Message: `msg`,
    `message`, `text`, `log`, `event`.
  - `_raw` isn't a column next to other fields. When every shown field is empty
    for a row, the row shows its raw line across those columns. That covers
    non-JSON lines and JSON lines without any shown field.
- **Column widths.** The timestamp is fixed. Another column except the last
  is as wide as the widest value it has shown, capped at a quarter of the
  pane, so streaming `info` and `error` rows don't make the message column
  jump. The message column's cap is at least 40 cells, because other columns
  follow it and it's the one you read. The last column takes the rest.
- **Wide tables**
  - The timestamp is always shown, as the first column. It's pinned: it
    never scrolls, and a `│` separates it from the other columns.
  - The timestamp shows as `01-02 15:04:05.000` in local time: 18 cells,
    because it's on screen at all times.
  - When the columns are wider than the pane, `←`/`→` scroll them by whole
    columns, and Shift+`←`/`→` jump to the first or last column. Scrolling
    stops once the last column is fully in view. The offset is clamped when the
    columns change, and adding a column at the end doesn't move the view.
  - Whole columns fill the pane from the offset. The space left shows the
    next column cut off, so `→` brings it fully into view.
  - Markers are in the header row only. The `│` after the timestamp becomes
    `‹` when columns are hidden on the left, and the header's last cell
    becomes `›` when columns are hidden on the right. That tells a cut-off
    column apart from a value cut with `…`.
  - A newline in a value shows as `↵`.
- **Detail pane.** Enter opens the selected row's pretty-printed JSON in
  place of the table. Names are blue, strings green, numbers yellow, booleans
  cyan and `null` gray. Long lines wrap. `↑`/`↓` scroll it by one line. Esc
  closes it. It pages with the same keys as the table, and Home/End jump to
  the top or the bottom of the JSON.
- **Column picker**
  - `c` opens it, with type-to-narrow search over all known fields except
    `_raw`. Space toggles an entry. The timestamp isn't an entry, because it
    can't be hidden.
  - The first entry is "All fields". It's checked by default, and so is every
    field: the table shows the default columns, and a new field becomes a column
    when it appears.
  - Unchecking a field unchecks "All fields". The layout becomes the list of
    checked fields, and a new field stays hidden.
  - Checking every field by hand doesn't check "All fields" again, so new fields
    stay hidden. Only checking "All fields" brings back the default columns.
  - Unchecking "All fields" unchecks every field, which leaves an empty list.
    Checking fields then adds them in that order.
  - With a list, columns appear in the order added, with no reordering.
  - Ctrl+X checks "All fields", which resets to the default columns.
  - The layout is saved in the `columns` key of the config file:
    - "All fields": `columns` isn't set.
    - A list: `columns` is the shown fields in order, such as
      `["http.status", "http.method"]`. A saved field that hasn't appeared yet
      stays hidden until it does.
    - No fields: `columns` is `[]`. Every row shows its raw line after the
      timestamp, as a row does when every shown field is empty.
- **Histogram**
  - Counts the rows matching the filter. Bucket size comes from the visible
    span and the terminal width.
  - `←`/`→` move the cursor, and the window pans at the edges. `+`/`-` zoom
    in and out around the cursor.
  - The visible window also filters the table.
  - `=` pins the window to the live edge. While pinned, follow is on and the
    window slides with new data. Panning or zooming away from the live edge
    unpins it.
- **Focus**
  - Tab cycles focus histogram → filter → table.
  - `↑`/`↓` also walk that chain: down from the histogram goes to the filter,
    down from the filter goes to the table header, and down from the header
    goes to the newest row. Up retraces it, from the newest row only: on any
    other row, `↑` moves the selection. Hidden panes are skipped.
  - Tab into the table lands on the selected row, not the header. Entering
    the table with `↓` from the header selects the newest row. Neither
    resumes following, which only Home does.
  - `/` focuses the filter, and unhides it if it was hidden. It does nothing
    while the detail pane is shown, which Esc closes first.
  - The table has focus at startup.
- **Pane toggles.** Ctrl+G (graph), Ctrl+F (filter), Ctrl+T (table). Ctrl+F is
  removed from the filter text input's key map; `→` still moves its
  cursor.
- **Quit.** `q` (outside the filter) or Ctrl+C.
- **Keys in the table.** `←`/`→` and Shift+`←`/`→` scroll columns only while
  the table has focus, its header included. The histogram and the filter use
  them for their own cursors.
- **Keys outside the filter.** `+`, `-`, `=`, `c` and `q` act only when
  the filter doesn't have focus. While it does, they're typed as text.
- **Status bar**
  - One line at the bottom: key hints on the left, status on the right. It's
    always shown, and there's no `?` help screen.
  - The hints are the focused pane's keys, then `│`, then a global tail:
    `/ filter`, `^G^F^T panes`, `q quit`. In the filter, the tail is only
    `^C quit`, because `/` and `q` are typed as text there. In the detail
    pane, it has no `/ filter`, because `/` does nothing there.
  - Pane keys:
    - Row: `↑↓ select`, `⇧↑↓ page`, `home follow` (only while paused),
      `⏎ detail`, `←→ columns`, `c picker`.
    - Header: `⏎ flip order`, `←→ columns`.
    - Histogram: `←→ cursor`, `+- zoom`, `= live`.
    - Filter: `⏎ apply`.
    - Picker: `space toggle`, `^X reset`, `esc close`.
    - Detail: `↑↓ scroll`, `⇧↑↓ page`, `esc close`.
  - The hints use the short view of bubbles `help`: faint text, with `•`
    between hints. Each pane declares its keys once, as `key.Binding`s, and
    those both handle the keys and render the hints.
  - The status is always shown whole. The hints fall back in steps, never
    dropping single hints or cutting one:
    1. All hints, when they fit next to the status.
    2. Otherwise the pane keys only, without the `│` and the global tail.
    3. Otherwise no hints.

### Configuration

- Precedence, highest first:
  1. Flags
  2. Environment variables (`LOGI_` + the flag name in upper snake case,
     e.g. `LOGI_HIDE_HISTOGRAM`)
  3. Explicit config file (`--config` or `LOGI_CONFIG`)
  4. Implicit config file (`$XDG_CONFIG_HOME/logi/config.json`, else
     `~/.config/logi/config.json`, including on macOS)
  5. Defaults
- The config file is JSON.
- These preferences changed in the TUI are written to the config file in
  use: pane visibility, column layout, and row order. logi writes only the
  changed key, or removes it when a column reset unsets `columns`. It never calls viper's `WriteConfig`, which would also dump
  flag and environment overrides into the file.
- Flags: `--config`, `--time-field`, `--memory-limit`, `--hide-histogram`,
  `--hide-filter`, `--hide-log`.

### Out of scope

- Rotation and truncation handling.
- A persistent database.
- Saved queries.
- Mouse support.
- Multiple input files.
- Regex.
- Wildcards in the middle of field values.
- `kubectl` `--prefix` and `--timestamps` line prefixes.
- Column reordering.
- Scrolling inside a cell. A long value is cut with `…`, and the detail pane
  shows it whole.
- A stacked or per-level histogram.
- Aggregations other than count.
- Export.
- Themes.
- Ingest speed-ups, unless a real input needs them.

## Package layout

| Package | Owns |
|---|---|
| `main` (module root) | Wiring: config, input, store, program. |
| `config/` | viper and pflag loading, precedence, writing changed keys. |
| `ingest/` | Reading and following input, parsing and flattening lines, timestamp detection, batching. |
| `logstore/` | The DuckDB lifecycle (memory limit, temp directory), schema, the Appender, and the window, count and histogram queries. It also turns filters into SQL. The only package that writes SQL. |
| `kql/` | Filter parser, parsing straight into a `logstore.Filter`, with no separate AST. |
| `tui/` | Root model: layout, focus, the keys no pane handles, what one pane passes to another (such as the filter), status bar. |
| `tui/table/`, `tui/histogram/`, `tui/filterbar/`, `tui/picker/`, `tui/detail/` | One package per pane, with its own keys and queries. The table holds its page query, its scroll position, its selection and its default columns. |
| `cmd/genlogs/` | Synthetic log generator: streams like `tail -f` by default, writes a sized batch with `-size-mb`. For manual runs. |

## Deliverables

Each deliverable ends with you running logi and seeing something new. Make
test input with:

```bash
# A 50 MiB file, written as fast as possible.
go run ./cmd/genlogs -size-mb 50 > /tmp/app.log

# A trickle of about 5 lines per second until Ctrl-C, like `tail -f`. Append
# it to a file that `logi -f` follows, or pipe it in. `-rate` changes the speed,
# and `-start-time` sets the first timestamp, with the clock running in real
# time from there.
go run ./cmd/genlogs >> /tmp/app.log
go run ./cmd/genlogs | logi
```

The engine deliverables (E1–E4) are larger. After them, each deliverable is
one feature.

### Engine

| # | You run | You see | Built |
|---|---|---|---|
| E1 | `logi -f /tmp/app.log`, `kubectl logs -f … \| logi`, and `go run ./cmd/genlogs >> /tmp/app.log` in another shell | Raw lines in a one-column table, newest at the top, filling while loading. Appended lines arrive. Status bar: rows, rows/s, % loaded or `EOF`, and `following` or `paused`. `q` quits. | Module setup, reader and ingest goroutines, in-memory DuckDB with a fixed memory limit and private temp directory (stale ones cleaned up), Appender batching, `Ingested` messages, bubbletea v2 table querying only the rows on screen, arrival-order `ts`. |
| E2 | `logi /tmp/app.log` | Real columns: every field, level and message first. Lines that aren't JSON show their raw line across the row. | `jsontext` flattening, a `VARCHAR` column added per new field, `vals` column, detection of level and message fields, a width cap floor for the message column. |
| E3 | `logi /tmp/app.log` | Rows sorted by their own timestamps, newest on top. Late lines don't move a scrolled view. | Timestamp detection and parsing, `ts` from the line with arrival time as fallback, keyset scrolling on `(ts, id)`, follow while at the top. |
| E4 | `LOGI_TIME_FIELD=time logi --memory-limit 512MB /tmp/app.log` and `logi --help` | Flags, environment and config files all take effect, in precedence order. | `config/` with viper and pflag, `--config`, `--time-field`, `--memory-limit`. |

### Features

| # | You see | Built |
|---|---|---|
| F1 | Enter opens a row's pretty-printed JSON in a frame titled with its timestamp, Esc closes it. | `tui/detail`. |
| F2 | `/` focuses a filter bar. `level:error` plus Enter filters the table. Typos show an inline error. | `tui/filterbar`, `kql` with a single `field:value` term parsed into a `logstore.Filter`, which `logstore` renders as `WHERE`, cancelling superseded queries. The root model applies it on Enter, and shows a parse error under the bar. |
| F3 | `↑`/`↓` move a highlighted row, and the view scrolls only at the edges. PgUp/PgDn and Shift+`↑`/`↓` page the table and the detail pane. Home selects the newest row and follows, End the oldest. Enter opens the selected row. Moving off the newest row pauses following, and late lines don't move the selected row. | A page query anchored on the selection: `PageQuery` takes the selected cursor (nil to follow), a move and a screen line, and `logstore` limits them at both ends, keeping the page full. A selection in the table kept by its row and screen line, paging that keeps it on its screen line, following as its own state, `shift+up`/`shift+down` next to `pgup`/`pgdown`, Home/End in the table and the detail pane. |
| F4 | `↓` in the filter moves focus to the table, and `↑` on the newest row moves it back. The selected row turns faint while the table doesn't have focus. | Focus chain in the root model, the table leaving on `↑` from the newest row through a message, `Focus` and `Blur` on the table. |
| F5 | Tab cycles focus between the filter and the table, landing on the selected row. | Tab in the root's key map, walking the same chain as the arrows. |
| F6 | A header row shows the column names. `↑`/`↓` stop on it between the filter and the newest row. | Header row cut with `…` to the column widths, the header as a focus stop, `↓` from it selecting the newest row without resuming following. |
| F7 | `service:billing AND (level:warn OR level:error)`, `NOT level:debug`. | Boolean operators, parentheses, implicit AND. |
| F8 | `http.status>=500`. | Numeric comparisons with `TRY_CAST`. |
| F9 | `msg:cache*`, `msg:*timeout`, `msg:*reset*`. | Wildcards at the front and back. |
| F10 | `level:~ERROR`. | Case-insensitive terms. |
| F11 | A bare `timeout` matches anywhere in the values. | Free-text terms over `vals`. |
| F12 | A histogram above the filter, filling in live as rows load. | `tui/histogram`, bucket query, bucket size from the terminal width, throttled refresh. Joins the focus chain. |
| F13 | The histogram reshapes when the filter changes. | Filter shared between the histogram and table queries. |
| F14 | In the histogram, `←`/`→` move a cursor, and `+`/`-` zoom around it. | Window state: span and cursor. |
| F15 | Zooming or panning narrows the table to the visible window. | Window combined with the filter (AND) in table queries. |
| F16 | `=` jumps back to the live edge and follows. Panning away stops following. | Pinned and unpinned states, linked to table follow. |
| F17 | `c` opens a column picker, with "All fields" and every field checked. Unchecking a field hides its column, and new fields then stay hidden. | `tui/picker`, "All fields" entry, list of known fields with type-to-narrow search. |
| F18 | Adding columns past the screen width makes the table scroll: `←`/`→` by one column, Shift+`←`/`→` to the first or last. The timestamp stays put, and `‹`/`›` in the header show hidden columns. | Column offset with clamping, timestamp pinned first behind `│`, header markers, the next column cut off at the right edge, the 18-cell local timestamp, `↵` for newlines. |
| F19 | Columns are remembered on the next run, including with another file. Fields missing from that file stay hidden until they appear. | `columns` written to and read from the config file: unset for "All fields", the shown fields for a list, `[]` for none. Writing a single key back to the selected config file. |
| F20 | Ctrl+X in the picker restores the default columns. | Reset to "All fields", plus removing `columns` from the config file. |
| F21 | Enter on the table header flips newest at the top or the bottom, with `▼`/`▲` on the timestamp header, and it's remembered. | Order toggle, follow at either end, persisted. |
| F22 | Ctrl+G, Ctrl+F and Ctrl+T hide and show the panes, and it's remembered. `/` brings the filter back. | Pane visibility in the config file, layout reflow, Ctrl+F removed from the text input's key map. |
| F23 | `logi --hide-histogram /tmp/app.log` and `LOGI_HIDE_LOG=1 logi …`. | `--hide-*` flags and environment variables, through config precedence. |
| F24 | Key hints for the focused pane on the left of the status bar, then `/`, `^G^F^T` and `q`. They change as focus moves. A narrower terminal drops the global keys, then all hints, and the status stays whole. | bubbles `help` over the `key.Binding`s that each pane's `keyMap` already handles keys with, the root's bindings as the global tail (a disabled binding shows no hint), and the fallback from all hints to pane keys to none. |
