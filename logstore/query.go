package logstore

import (
	"context"
	"database/sql"
	"fmt"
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
// Only the rows that q.Filter keeps count. The rows are read last, in a
// separate query, so rows that arrive in between can push the selection to
// another line, which Line reports.
func (s *Store) Page(ctx context.Context, q PageQuery) (Page, error) {
	if q.Limit <= 0 {
		return Page{}, nil
	}

	// Render the filter once, so that a column added between the queries
	// can't make them disagree.
	s.mu.RLock()
	filter := render(q.Filter, s.columns)
	s.mu.RUnlock()

	selected, err := s.selection(ctx, q, filter)
	if err != nil || selected == nil {
		return Page{}, err
	}

	above, err := s.cursorsAround(ctx, selected, ">", "ASC", q.Limit-1, filter)
	if err != nil {
		return Page{}, err
	}

	below, err := s.cursorsAround(ctx, selected, "<=", "DESC", q.Limit, filter)
	if err != nil {
		return Page{}, err
	}

	line := min(max(q.Line, 0), q.Limit-1, len(above))
	line = max(line, min(q.Limit-len(below), len(above)))

	top := selected
	if line > 0 {
		top = &above[line-1]
	}

	rows, err := s.rowsFrom(ctx, top, q.Limit, q.Fields, filter)
	if err != nil {
		return Page{}, err
	}

	for i, row := range rows {
		if row.ID == selected.ID {
			line = i

			break
		}
	}

	return Page{Rows: rows, Selected: selected, Line: line}, nil
}

// selection returns the row that q selects, or nil when no row matches.
func (s *Store) selection(
	ctx context.Context,
	q PageQuery,
	filter condition,
) (*Cursor, error) {
	var (
		start *Cursor
		err   error
	)

	if q.Oldest {
		start, err = s.first(ctx, nil, "<=", "ASC", filter)
	} else {
		start, err = s.first(ctx, q.Selected, "<=", "DESC", filter)
	}

	if err != nil {
		return nil, err
	}

	if start == nil && q.Selected != nil && !q.Oldest {
		start, err = s.first(ctx, q.Selected, ">", "ASC", filter)
		if err != nil {
			return nil, err
		}
	}

	if start == nil || q.Move == 0 {
		return start, nil
	}

	if q.Move > 0 {
		// The cursors start at start, so index q.Move is q.Move rows older.
		cursors, err := s.cursorsAround(
			ctx, start, "<=", "DESC", q.Move+1, filter,
		)
		if err != nil {
			return nil, err
		}

		return &cursors[len(cursors)-1], nil
	}

	// The cursors start at the row just above start, so the last one is
	// -q.Move rows newer, or the newest row.
	cursors, err := s.cursorsAround(ctx, start, ">", "ASC", -q.Move, filter)
	if err != nil {
		return nil, err
	}

	if len(cursors) == 0 {
		return start, nil
	}

	return &cursors[len(cursors)-1], nil
}

// first returns the first cursor that cursorsAround returns for the same
// arguments, or nil when there is none.
func (s *Store) first(
	ctx context.Context,
	from *Cursor,
	op string,
	order string,
	filter condition,
) (*Cursor, error) {
	cursors, err := s.cursorsAround(ctx, from, op, order, 1, filter)
	if err != nil || len(cursors) == 0 {
		return nil, err
	}

	return &cursors[0], nil
}

// cursorsAround returns the cursors of the rows whose cursor compares to from
// with op, in the given order, up to limit of them. A nil from matches every
// row. Only the rows that filter keeps count.
func (s *Store) cursorsAround(
	ctx context.Context,
	from *Cursor,
	op string,
	order string,
	limit int,
	filter condition,
) ([]Cursor, error) {
	where, args := whereClause(cursorFilter(from, op), filter)

	query := fmt.Sprintf(
		"SELECT id, ts FROM logs%s ORDER BY ts %s, id %s LIMIT ?",
		where,
		order,
		order,
	)

	rows, err := s.db.QueryContext(ctx, query, append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("query cursors: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var cursors []Cursor

	for rows.Next() {
		var (
			c  Cursor
			ts int64
		)

		err = rows.Scan(&c.ID, &ts)
		if err != nil {
			return nil, fmt.Errorf("scan cursor: %w", err)
		}

		c.TS = time.Unix(0, ts).UTC()
		cursors = append(cursors, c)
	}

	err = rows.Err()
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
	var query strings.Builder

	query.WriteString("SELECT id, ts, raw")

	s.mu.RLock()

	for _, field := range fields {
		// A field with no column has no value in any row. The column name is
		// generated, so it needs no escaping beyond the quotes.
		name, ok := s.columns[field]
		if ok {
			fmt.Fprintf(&query, `, COALESCE("%s", '')`, name)
		} else {
			query.WriteString(", ''")
		}
	}

	s.mu.RUnlock()

	where, args := whereClause(cursorFilter(from, "<="), filter)

	query.WriteString(" FROM logs")
	query.WriteString(where)
	query.WriteString(" ORDER BY ts DESC, id DESC LIMIT ?")

	rows, err := s.db.QueryContext(ctx, query.String(), append(args, limit)...)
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
