package logstore

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Row is one stored log line.
type Row struct {
	// ID is the id that Append stored with the row.
	ID int64
	// TS is the time that Append stored with the row, in UTC.
	TS time.Time
	// Raw is the line as read.
	Raw string
	// Values holds the value of each field passed to Page, in the same
	// order. A field the row has no value for, or the store has never seen,
	// has "".
	Values []string
}

// Cursor is a row's place in the (ts, id) order. In a query, a nil *Cursor
// stands for the newest row, wherever it is.
type Cursor struct {
	TS time.Time
	ID int64
}

// Cursor returns the row's place in the order.
func (r Row) Cursor() *Cursor {
	return &Cursor{TS: r.TS, ID: r.ID}
}

// PageQuery asks for a page of rows, newest first, ordered by (ts, id)
// descending, around a selected row.
type PageQuery struct {
	// Selected is the selected row. Nil means the newest row, so the page
	// follows new rows.
	Selected *Cursor
	// Move moves the selection before the page is read: a positive Move goes
	// to older rows, a negative one to newer rows. The selection stops at the
	// newest and the oldest rows.
	Move int
	// Oldest starts the selection at the oldest row instead of Selected.
	Oldest bool
	// Line is the line of the page the selection should be on, counted from
	// the top.
	Line int
	// Limit is the number of rows to return.
	Limit int
	// Fields are the fields to read a value for in each row.
	Fields []string
	// Filter keeps only the rows it matches, before the selection moves and
	// the page is read. Nil keeps every row.
	Filter Filter
}

// Page is a window of rows, newest first, around the selected row.
type Page struct {
	// Rows are the rows of the page, newest first. Each has one value per
	// field in the query.
	Rows []Row
	// Selected is the selected row, which Rows holds at index Line. It is nil
	// only when no row matches.
	Selected *Cursor
	// Line is the index of the selected row in Rows.
	Line int
}

// Page moves the selection of q and returns up to q.Limit rows around it,
// with the selection on q.Line when it can be.
//
// The selection starts at q.Selected, or at the first match below it when
// that row doesn't match the filter, or at the nearest match above when none
// is below. q.Oldest starts it at the oldest row instead. It then moves by
// q.Move, and stops at the newest and the oldest rows.
//
// The selection's line is q.Line, within the page, but it can't have more
// rows above it than there are newer rows. It moves down when the page would
// otherwise be short of rows that exist above it, so the page stays full
// near the oldest row.
//
// Only the rows that q.Filter keeps count.
func (s *Store) Page(ctx context.Context, q PageQuery) (Page, error) {
	if q.Limit <= 0 {
		return Page{}, nil
	}

	// Render the filter once, so that a column added between the queries
	// can't make them disagree.
	s.mu.RLock()
	filter := render(q.Filter, s.columns)
	s.mu.RUnlock()

	// While the table follows, the page is the newest rows, so it needs no
	// window. A nil top reads from the newest row.
	var top, selected *Cursor

	if q.Selected != nil || q.Move > 0 || q.Oldest {
		cursors, start, err := s.window(ctx, q, filter)
		if err != nil || len(cursors) == 0 {
			return Page{}, err
		}

		i := min(max(start+q.Move, 0), len(cursors)-1)

		// i is also the number of newer rows above the selection, and the
		// window holds enough of them to fill a page when they exist.
		line := min(max(q.Line, 0), q.Limit-1, i)
		line = max(line, min(q.Limit-(len(cursors)-i), i))

		selected = &cursors[i]
		top = &cursors[i-line]
	}

	rows, err := s.rowsFrom(ctx, top, q.Limit, q.Fields, filter)
	if err != nil || len(rows) == 0 {
		return Page{}, err
	}

	if selected == nil {
		selected = rows[0].Cursor()
	}

	// Rows that arrived after the window was read can push the selected row
	// to another line, or, in the rarest case, off the page.
	line := slices.IndexFunc(
		rows,
		func(r Row) bool { return r.ID == selected.ID },
	)
	if line < 0 {
		line = len(rows) - 1
		selected = rows[line].Cursor()
	}

	return Page{Rows: rows, Selected: selected, Line: line}, nil
}

// window returns the cursors around where the selection of q starts, newest
// first, and the index of the start among them. It has enough of them on each
// side of the start to move the selection by q.Move and to fill a page around
// it, wherever it lands. It reads only cursors, in one query, because sorting
// whole rows costs more than reading the page's rows again.
func (s *Store) window(
	ctx context.Context,
	q PageQuery,
	filter condition,
) ([]Cursor, int, error) {
	// The one extra newer row covers a start that has no match below it, and
	// so is itself a newer row.
	older := q.Limit + max(q.Move, 0)
	newer := q.Limit + max(-q.Move, 0)

	part := func(c condition, order string, limit int) (string, []any) {
		where, args := whereClause(c, filter)
		query := fmt.Sprintf(
			"SELECT id, ts FROM logs%s ORDER BY ts %s, id %s LIMIT ?",
			where,
			order,
			order,
		)

		return query, append(args, limit)
	}

	var (
		query string
		args  []any
	)

	switch {
	case q.Oldest:
		query, args = part(condition{}, "ASC", newer+1)
	case q.Selected == nil:
		query, args = part(condition{}, "DESC", older)
	default:
		below, belowArgs := part(cursorFilter(q.Selected, "<="), "DESC", older)
		above, aboveArgs := part(cursorFilter(q.Selected, ">"), "ASC", newer)
		query = fmt.Sprintf(
			"SELECT * FROM (%s) UNION ALL SELECT * FROM (%s) "+
				"ORDER BY ts DESC, id DESC",
			below,
			above,
		)
		args = append(belowArgs, aboveArgs...)
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("query cursors: %w", err)
	}
	defer func() { _ = rows.Close() }()

	cursors, err := scanCursors(rows, older+newer)
	if err != nil {
		return nil, 0, err
	}

	switch {
	case q.Oldest:
		slices.Reverse(cursors)

		return cursors, len(cursors) - 1, nil
	case q.Selected == nil:
		return cursors, 0, nil
	}

	start := 0
	for start < len(cursors) && cursors[start].newerThan(*q.Selected) {
		start++
	}

	// Without a match at or below q.Selected, the nearest one above is the
	// oldest of the cursors read.
	return cursors, min(start, len(cursors)-1), nil
}

// newerThan reports whether c comes after other in the (ts, id) order.
func (c Cursor) newerThan(other Cursor) bool {
	return c.TS.After(other.TS) || c.TS.Equal(other.TS) && c.ID > other.ID
}

// scanCursors reads rows of id and ts into Cursors.
func scanCursors(rows *sql.Rows, limit int) ([]Cursor, error) {
	cursors := make([]Cursor, 0, limit)

	for rows.Next() {
		var (
			c  Cursor
			ts int64
		)

		err := rows.Scan(&c.ID, &ts)
		if err != nil {
			return nil, fmt.Errorf("scan cursor: %w", err)
		}

		c.TS = time.Unix(0, ts).UTC()
		cursors = append(cursors, c)
	}

	err := rows.Err()
	if err != nil {
		return nil, fmt.Errorf("read cursors: %w", err)
	}

	return cursors, nil
}

// cursorFilter returns a condition that keeps the rows whose (ts, id) compares
// to c with op, which is "<=" or ">". A nil c keeps every row.
func cursorFilter(c *Cursor, op string) condition {
	if c == nil {
		return condition{}
	}

	ts := c.TS.UnixNano()
	strict := strings.TrimSuffix(op, "=")

	// Spelling out the comparison is about 3x faster than comparing the row
	// value, as in (ts, id) <= (?, ?).
	return condition{
		sql:  fmt.Sprintf("ts %s ? OR (ts = ? AND id %s ?)", strict, op),
		args: []any{ts, ts, c.ID},
	}
}

// selectColumns returns the columns to select for rows of fields: id, ts,
// raw, then one value per field. The caller holds s.mu.
func (s *Store) selectColumns(fields []string) string {
	var b strings.Builder

	b.WriteString("id, ts, raw")

	for _, field := range fields {
		// A field with no column has no value in any row. The column name is
		// generated, so it needs no escaping beyond the quotes.
		name, ok := s.columns[field]
		if ok {
			fmt.Fprintf(&b, `, COALESCE("%s", '')`, name)
		} else {
			b.WriteString(", ''")
		}
	}

	return b.String()
}

// rowsFrom returns up to limit rows, newest first, starting at from, which is
// the newest row when nil. Each Row has one value per entry in fields. Only the
// rows that filter keeps count.
func (s *Store) rowsFrom(
	ctx context.Context,
	from *Cursor,
	limit int,
	fields []string,
	filter condition,
) ([]Row, error) {
	s.mu.RLock()
	columns := s.selectColumns(fields)
	s.mu.RUnlock()

	where, args := whereClause(cursorFilter(from, "<="), filter)
	query := fmt.Sprintf(
		"SELECT %s FROM logs%s ORDER BY ts DESC, id DESC LIMIT ?",
		columns,
		where,
	)

	rows, err := s.db.QueryContext(ctx, query, append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("query rows: %w", err)
	}
	defer func() { _ = rows.Close() }()

	return scanRows(rows, limit, len(fields))
}

// scanRows reads rows of id, ts, raw and nFields values into Rows.
func scanRows(rows *sql.Rows, limit int, nFields int) ([]Row, error) {
	result := make([]Row, 0, limit)

	for rows.Next() {
		r := Row{Values: make([]string, nFields)}

		dest := make([]any, 0, 3+nFields)
		var ts int64

		dest = append(dest, &r.ID, &ts, &r.Raw)

		for i := range r.Values {
			dest = append(dest, &r.Values[i])
		}

		err := rows.Scan(dest...)
		if err != nil {
			return nil, fmt.Errorf("scan row: %w", err)
		}

		r.TS = time.Unix(0, ts).UTC()
		result = append(result, r)
	}

	err := rows.Err()
	if err != nil {
		return nil, fmt.Errorf("read rows: %w", err)
	}

	return result, nil
}
