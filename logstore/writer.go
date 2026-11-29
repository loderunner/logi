package logstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/duckdb/duckdb-go/v2"
)

// fixedColumns is the number of columns before the field columns: id, ts, raw
// and vals.
const fixedColumns = 4

// Writer appends rows to the logs table with a DuckDB Appender on a dedicated
// connection. It is not safe for concurrent use. Rows are visible to queries
// after Flush.
//
// The Appender's columns are fixed when it opens, so when a row has a field the
// table hasn't seen, the Writer flushes, closes the Appender, adds the
// columns and opens a new Appender.
type Writer struct {
	store *Store
	conn  *sql.Conn
	app   *duckdb.Appender

	// stored lists the fields that have a column, in column order after the
	// fixed columns.
	stored []string
	// pos maps a field to its index in stored.
	pos map[string]int
	// added lists the fields added since the last Flush.
	added []string
	// row is the buffer for the values of one row.
	row []driver.Value
}

// NewWriter opens a Writer. Close it before closing the Store.
func (s *Store) NewWriter(ctx context.Context) (*Writer, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("get connection: %w", err)
	}

	w := &Writer{store: s, conn: conn, pos: make(map[string]int)}

	err = w.openAppender()
	if err != nil {
		_ = conn.Close()
		return nil, err
	}

	return w, nil
}

// openAppender opens an Appender with the logs table's current columns.
func (w *Writer) openAppender() error {
	err := w.conn.Raw(func(driverConn any) error {
		var appErr error

		w.app, appErr = duckdb.NewAppenderFromConn(
			driverConn.(driver.Conn),
			"",
			"logs",
		)

		return appErr
	})
	if err != nil {
		return fmt.Errorf("open appender: %w", err)
	}

	return nil
}

// Append adds a row with the value of each of its fields. A field that no row
// has had before gets a new column, and earlier rows have no value for it.
// The row isn't visible to queries until Flush.
//
// The id and ts place the row in the order that Page reads. The raw is the
// line as read, and vals is the text of its values, for free-text search.
// ts is stored as Unix nanoseconds, so it must be between the years 1678 and
// 2262.
func (w *Writer) Append(
	id int64,
	ts time.Time,
	raw, vals string,
	fields map[string]string,
) error {
	err := w.addColumns(fields)
	if err != nil {
		return err
	}

	w.row = w.row[:0]
	w.row = append(w.row, id, ts.UnixNano(), validUTF8(raw), validUTF8(vals))

	for range w.stored {
		w.row = append(w.row, nil)
	}

	for field, value := range fields {
		w.row[fixedColumns+w.pos[field]] = validUTF8(value)
	}

	err = w.app.AppendRow(w.row...)
	if err != nil {
		return fmt.Errorf("append row: %w", err)
	}

	return nil
}

// validUTF8 replaces each invalid byte of s with U+FFFD. The Appender turns
// a VARCHAR that isn't valid UTF-8 into NULL without an error, and logs
// can contain any bytes.
func validUTF8(s string) string {
	return strings.ToValidUTF8(s, "\uFFFD")
}

// addColumns adds a column for each of fields that has none, in sorted
// order so the result doesn't depend on map iteration.
func (w *Writer) addColumns(fields map[string]string) error {
	var missing []string

	for field := range fields {
		_, ok := w.pos[field]
		if !ok {
			missing = append(missing, field)
		}
	}

	if len(missing) == 0 {
		return nil
	}

	slices.Sort(missing)

	// Closing the Appender flushes it, so the rows it holds are stored
	// before the table changes.
	err := w.app.Close()
	if err != nil {
		return fmt.Errorf("close appender: %w", err)
	}

	for _, field := range missing {
		name := "k" + strconv.Itoa(len(w.stored)+1)

		_, err = w.conn.ExecContext(
			context.Background(),
			fmt.Sprintf("ALTER TABLE logs ADD COLUMN %s VARCHAR", name),
		)
		if err != nil {
			return fmt.Errorf("add column for field %q: %w", field, err)
		}

		w.pos[field] = len(w.stored)
		w.stored = append(w.stored, field)
		w.added = append(w.added, field)

		w.store.mu.Lock()
		w.store.columns[field] = name
		w.store.mu.Unlock()
	}

	return w.openAppender()
}

// Restamp sets ts on every row with an id below beforeID, including rows
// appended but not yet flushed. The constraint on ts is the same as for
// Append.
func (w *Writer) Restamp(beforeID int64, ts time.Time) error {
	// The UPDATE sees only flushed rows. Flushing the Appender, not the Writer,
	// leaves the added fields for the next Flush to report.
	err := w.app.Flush()
	if err != nil {
		return fmt.Errorf("flush appender: %w", err)
	}

	_, err = w.conn.ExecContext(
		context.Background(),
		"UPDATE logs SET ts = ? WHERE id < ?",
		ts.UnixNano(),
		beforeID,
	)
	if err != nil {
		return fmt.Errorf("update ts: %w", err)
	}

	return nil
}

// Flush makes the appended rows visible to queries. It returns the fields that
// got a column since the last call, in the order they were added, and
// forgets them.
func (w *Writer) Flush() ([]string, error) {
	err := w.app.Flush()
	if err != nil {
		return nil, fmt.Errorf("flush appender: %w", err)
	}

	added := w.added
	w.added = nil

	return added, nil
}

// Close flushes the appender and releases the connection.
func (w *Writer) Close() error {
	appErr := w.app.Close()
	connErr := w.conn.Close()

	return errors.Join(appErr, connErr)
}
