// Package table is the table pane. It loads the rows on screen, newest first,
// and renders them as a table: a timestamp column, then one column per field.
package table

import (
	"context"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/loderunner/logi/ingest"
	"github.com/loderunner/logi/logstore"
	"github.com/loderunner/logi/tui/termtext"
)

const (
	// ellipsis ends a value that was cut short.
	ellipsis = "…"
	// separator goes between columns.
	separator = " "
	// maxColumnShare caps a column that isn't the last at 1/maxColumnShare of
	// the pane, so one long value can't push the others off screen.
	maxColumnShare = 4
	// minMessageCap is the least the message column's cap can be. The message
	// is the column you read, so a narrow pane doesn't squeeze it down to
	// 1/maxColumnShare of the pane like the others.
	minMessageCap = 40
)

// selectedStyle draws the selected row.
var selectedStyle = lipgloss.NewStyle().Reverse(true)

// Model is the table pane. It loads the page of rows it shows, newest first,
// from its source, and queries again when ingest reports new rows, when the
// selection moves, and when its height, its columns or its filter change. One
// row is selected, in reverse video. The view is anchored on it and on its
// line, so rows that arrive late don't move it.
//
// A row's Values are its cells after the timestamp, one per column. When all
// of them are empty, the row shows its Raw line across those columns instead,
// which covers lines that aren't JSON and lines without the fields being shown.
type Model struct {
	source Rows
	keyMap keyMap

	rows          []logstore.Row
	width, height int

	// fields lists every field seen so far, in order of appearance.
	// timeField is the one the timestamp came from, or "" until ingest has
	// found it. columns are the fields shown after the timestamp, as
	// defaultColumns picks them.
	fields    []string
	timeField string
	columns   []string

	// filter is the filter of every query, or nil for every row.
	filter logstore.Filter

	// widths[i] is the widest cell shown so far in column i. It only grows
	// until the columns change, so a column doesn't jump when a short value
	// follows a long one.
	widths []int

	// message and level are the indexes of the message and level columns, or
	// noColumn.
	message, level int

	// selected is the cursor of the selected row, or nil until a page has
	// one. It comes from the last page and is never changed in place, so
	// copies of the model share it. line is the line it is on.
	selected *logstore.Cursor
	line     int
	// following is whether the table follows new rows, with the newest row
	// selected on the first line. Only Home turns it back on.
	following bool
	// move is the number of rows the keys have asked to move the selection
	// since the last page arrived: positive is older, negative is newer.
	// oldest is whether End has asked for the oldest row since then, which
	// the move starts from. Each query repeats them, so a query that a newer
	// one replaces loses no key press.
	move   int
	oldest bool

	// gen numbers page queries. cancel stops the one in flight. A page with
	// an older gen is dropped.
	gen    int
	cancel context.CancelFunc
}

// noColumn is the index of a column the table doesn't have.
const noColumn = -1

// keyMap is the keys the table handles.
type keyMap struct {
	Up, Down, PageUp, PageDown key.Binding
	// Newest selects the newest row and follows new rows. Oldest selects the
	// oldest row.
	Newest, Oldest key.Binding
	// Open asks to open the selected row in the detail pane.
	Open key.Binding
}

// OpenMsg asks the parent to show Row in the detail pane.
type OpenMsg struct {
	Row logstore.Row
}

// New returns an empty table that loads its pages from source. It shows the
// raw line as its only column until ingest reports fields.
func New(source Rows) Model {
	columns := defaultColumns(nil, "")

	return Model{
		source: source,
		keyMap: keyMap{
			Up:   key.NewBinding(key.WithKeys("up")),
			Down: key.NewBinding(key.WithKeys("down")),
			// MacBook keyboards have no PgUp/PgDn keys, hence Shift+arrows.
			PageUp:   key.NewBinding(key.WithKeys("pgup", "shift+up")),
			PageDown: key.NewBinding(key.WithKeys("pgdown", "shift+down")),
			Newest:   key.NewBinding(key.WithKeys("home")),
			Oldest:   key.NewBinding(key.WithKeys("end")),
			Open:     key.NewBinding(key.WithKeys("enter")),
		},
		following: true,
		columns:   columns,
		message:   messageIndex(columns),
		level:     levelIndex(columns),
	}
}

// SetSize returns the table resized to width columns and height lines. A page
// holds as many rows as the table shows, so a new height loads the page again,
// around the same selected row.
func (m Model) SetSize(width, height int) (Model, tea.Cmd) {
	resized := height != m.height
	m.width = width
	m.height = height

	if !resized {
		return m, nil
	}

	return m.refresh()
}

// SetFilter returns the table filtered by f, or showing every row when f is
// nil, and the query that loads the page again around the same selected row.
// When that row doesn't match, the first match below it is selected.
func (m Model) SetFilter(f logstore.Filter) (Model, tea.Cmd) {
	m.filter = f

	return m.refresh()
}

// Following reports whether the table follows new rows. It does at first,
// stops once the selection moves off the newest row, and starts again on
// Home.
func (m Model) Following() bool {
	return m.following
}

// Update handles the keys that scroll the table and open the selected row,
// the progress reports of ingest, which bring new rows and fields, and the
// pages of its own queries.
func (m Model) Update(msg tea.Msg) (Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		return m.key(msg)

	case ingest.Ingested:
		m = m.addFields(msg.NewFields, msg.TimeField)

		return m.refresh()

	case PageMsg:
		if msg.gen != m.gen {
			return m, nil
		}

		// A page without rows has no selection, so the last one stays.
		if msg.page.Selected != nil {
			m.selected = msg.page.Selected
		}

		m.line = msg.page.Line
		m.move = 0
		m.oldest = false
		m = m.setRows(msg.page.Rows)
	}

	return m, nil
}

// key handles a key press. Enter on an empty table opens nothing.
func (m Model) key(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	switch {
	case key.Matches(msg, m.keyMap.Up):
		return m.moveSelection(-1, -1)
	case key.Matches(msg, m.keyMap.Down):
		return m.moveSelection(1, 1)
	case key.Matches(msg, m.keyMap.PageUp):
		return m.moveSelection(-m.height, 0)
	case key.Matches(msg, m.keyMap.PageDown):
		return m.moveSelection(m.height, 0)
	case key.Matches(msg, m.keyMap.Newest):
		m.following = true
		m.line = 0
		m.move = 0
		m.oldest = false

		return m.refresh()
	case key.Matches(msg, m.keyMap.Oldest):
		m.following = false
		m.move = 0
		m.oldest = true

		return m.refresh()
	case key.Matches(msg, m.keyMap.Open):
		if m.line >= len(m.rows) {
			return m, nil
		}

		row := m.rows[m.line]

		return m, func() tea.Msg { return OpenMsg{Row: row} }
	}

	return m, nil
}

// moveSelection asks to move the selection by n rows, positive for older
// rows, and its line by lines within the screen, and loads the page again.
// The arrows move both, so the view scrolls only when the selection would
// leave the screen. The page keys move only the rows, so the view scrolls
// under a selection that keeps its line. The store stops both at the ends.
//
// While the table follows, the newest row is selected, so moving to newer
// rows does nothing, and moving to older rows stops following.
func (m Model) moveSelection(n, lines int) (Model, tea.Cmd) {
	if m.following && n < 0 {
		return m, nil
	}

	m.following = false
	m.move += n
	m.line = min(max(m.line+lines, 0), max(m.height-1, 0))

	return m.refresh()
}

// addFields records newly seen fields and the time field and, when they
// change the default columns, switches to them and forgets the column widths.
// The query that follows loads the rows for the new columns, and its
// generation number drops the pages of the old ones.
func (m Model) addFields(newFields []string, timeField string) Model {
	m.fields = append(m.fields, newFields...)
	m.timeField = timeField

	columns := defaultColumns(m.fields, m.timeField)
	if slices.Equal(columns, m.columns) {
		return m
	}

	m.columns = columns
	m.message = messageIndex(columns)
	m.level = levelIndex(columns)
	m.widths = nil
	m.widths = m.grownWidths(m.rows)

	return m
}

// setRows returns the table showing rows, which it keeps without copying.
// Every row must have one Value per column.
func (m Model) setRows(rows []logstore.Row) Model {
	m.rows = rows
	m.widths = m.grownWidths(rows)

	return m
}

// grownWidths returns the column widths widened to fit rows. It returns a
// new slice, because a copy of the model may still use the old one.
func (m Model) grownWidths(rows []logstore.Row) []int {
	var widths []int

	for _, row := range rows {
		if showsRaw(row) {
			continue
		}

		if widths == nil {
			widths = make([]int, len(row.Values))
			copy(widths, m.widths)
		}

		for i, value := range row.Values {
			widths[i] = max(
				widths[i],
				ansi.StringWidth(termtext.Sanitize(value)),
			)
		}
	}

	if widths == nil {
		return m.widths
	}

	return widths
}

// showsRaw reports whether the row has no cell to show.
func showsRaw(row logstore.Row) bool {
	for _, value := range row.Values {
		if value != "" {
			return false
		}
	}

	return true
}

// View renders one line per row, cut to the width, then blank lines up to the
// height.
func (m Model) View() string {
	if m.width <= 0 || m.height <= 0 {
		return ""
	}

	lines := make([]string, m.height)

	for i, row := range m.rows[:min(len(m.rows), m.height)] {
		lines[i] = m.render(row, i == m.line)
	}

	return strings.Join(lines, "\n")
}

// timeLayout is the layout of FormatTime.
const timeLayout = "2006-01-02 15:04:05.000"

// FormatTime formats t as the timestamp column shows it, in UTC to the
// millisecond.
func FormatTime(t time.Time) string {
	return t.UTC().Format(timeLayout)
}

// render renders one row, cut to the width. A selected row is in reverse
// video and padded to the width, so the highlight spans the pane.
func (m Model) render(row logstore.Row, selected bool) string {
	c := clip{left: m.width}

	c.value(FormatTime(row.TS))
	c.gap(separator)

	var level span
	if showsRaw(row) {
		c.value(termtext.Sanitize(row.Raw))
	} else {
		level = m.writeCells(&c, row.Values, selected)
	}

	if selected {
		c.gap(strings.Repeat(" ", c.left))

		return level.render(c.b.String(), selectedStyle)
	}

	// A row that ends in empty cells would otherwise end in spaces.
	return level.render(strings.TrimRight(c.b.String(), " "), lipgloss.Style{})
}

// writeCells writes the cells of a row. Each is padded to its column's width
// except the last, which is padded to the end of the line. It returns the span
// of the level cell, which is empty when the row has no known level.
func (m Model) writeCells(c *clip, values []string, selected bool) span {
	var level span

	for i, value := range values {
		value = termtext.Sanitize(value)
		cell, padding := value, ""

		if i < len(values)-1 {
			limit := m.width / maxColumnShare
			if i == m.message {
				limit = max(limit, minMessageCap)
			}

			// The widths cover the rows being shown.
			width := min(m.widths[i], limit)
			cell = ansi.Truncate(value, width, ellipsis)
			padding = strings.Repeat(" ", width-ansi.StringWidth(cell))
		}

		start := c.b.Len()
		c.value(cell)
		textEnd := c.b.Len()

		if i == len(values)-1 {
			padding = strings.Repeat(" ", c.left)
		}

		c.gap(padding)
		cellEnd := c.b.Len()

		if i < len(values)-1 {
			c.gap(separator)
		}

		if i != m.level {
			continue
		}

		// The style is chosen from the whole value, because a cut one such as
		// "wa…" no longer names its level.
		style, ok := levelStyle(value)
		if !ok {
			continue
		}

		// The color covers the text. On the selected row it is the background
		// of the whole cell, padding included.
		level = span{start: start, end: textEnd, style: style}
		if selected {
			level.end = cellEnd
			level.style = style.Reverse(true)
		}
	}

	return level
}

// span is the part of a line, in bytes from start to end, that has its own
// style.
type span struct {
	start, end int
	style      lipgloss.Style
}

// render returns line styled with base, except the span, which has its own
// style. The span is cut to the line, which may have been trimmed.
func (s span) render(line string, base lipgloss.Style) string {
	end := min(s.end, len(line))
	start := min(s.start, end)

	return renderRun(base, line[:start]) +
		renderRun(s.style, line[start:end]) +
		renderRun(base, line[end:])
}

// renderRun returns text in style, or nothing when text is empty, so that an
// empty run adds no escape sequences.
func renderRun(style lipgloss.Style, text string) string {
	if text == "" {
		return ""
	}

	return style.Render(text)
}

// clip writes a line of at most left more cells. Only a value cut short gets
// an ellipsis, so one shows that something is hidden. The line can end in a
// gap, or at the edge of a value that fits, and shows none.
type clip struct {
	b strings.Builder
	// left is the number of cells the line still has room for.
	left int
}

// value writes s, or the start of it with an ellipsis if it doesn't fit.
func (c *clip) value(s string) {
	c.write(s, ellipsis)
}

// gap writes padding or a separator, or the start of it if it doesn't fit.
func (c *clip) gap(s string) {
	c.write(s, "")
}

// write writes s, or the start of it ending in tail if it doesn't fit.
func (c *clip) write(s, tail string) {
	if c.left <= 0 {
		return
	}

	width := ansi.StringWidth(s)
	if width > c.left {
		s = ansi.Truncate(s, c.left, tail)
		width = c.left
	}

	c.b.WriteString(s)
	c.left -= width
}
