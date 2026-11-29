package table

import (
	"fmt"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/loderunner/logi/ingest"
	"github.com/loderunner/logi/logstore"
)

// liveTable is a table on a real store, so that a test can drive its keys
// and see where the store puts the selection.
type liveTable struct {
	t *testing.T
	m Model
	w *logstore.Writer
}

// newLiveTable returns a table of height page on a store holding rows 1 to
// n, where row id has the time id*10 and the raw line "r<id>", so row n is
// the newest. kind gives each row's kind field, or nil for none.
func newLiveTable(
	t *testing.T,
	n int64,
	kind func(id int64) string,
) *liveTable {
	t.Helper()

	t.Setenv("TMPDIR", t.TempDir())

	store, err := logstore.Open(
		t.Context(),
		logstore.Options{MemoryLimit: "1GiB"},
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	w, err := store.NewWriter(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = w.Close() })

	lt := &liveTable{t: t, w: w}

	for id := int64(1); id <= n; id++ {
		fields := map[string]string{"_raw": raw(id)}
		if kind != nil {
			fields = map[string]string{"kind": kind(id)}
		}

		lt.append(id, id*10, fields)
	}

	lt.m, _ = New(store).SetSize(40, page)
	lt.ingested()

	return lt
}

// raw is the raw line of the row with id.
func raw(id int64) string {
	return fmt.Sprintf("r%d", id)
}

// append stores the row id with the time ts and fields.
func (lt *liveTable) append(id, ts int64, fields map[string]string) {
	lt.t.Helper()

	err := lt.w.Append(id, time.Unix(0, ts), raw(id), "", fields)
	require.NoError(lt.t, err)

	_, err = lt.w.Flush()
	require.NoError(lt.t, err)
}

// late stores the row id with the time ts, after the others, and tells the
// table, as ingest does.
func (lt *liveTable) late(id, ts int64) {
	lt.t.Helper()

	lt.append(id, ts, map[string]string{"_raw": raw(id)})
	lt.ingested()
}

// ingested tells the table that rows arrived, and loads its page.
func (lt *liveTable) ingested() {
	lt.t.Helper()

	var cmd tea.Cmd
	lt.m, cmd = lt.m.Update(ingest.Ingested{Rows: 1})
	lt.run(cmd)
}

// press sends the keys to the table, and loads the page each one asks for.
func (lt *liveTable) press(keys ...tea.KeyPressMsg) {
	lt.t.Helper()

	for _, k := range keys {
		var cmd tea.Cmd
		lt.m, cmd = lt.m.Update(k)
		lt.run(cmd)
	}
}

// setFilter filters the table with f, and loads its page.
func (lt *liveTable) setFilter(f logstore.Filter) {
	lt.t.Helper()

	var cmd tea.Cmd
	lt.m, cmd = lt.m.SetFilter(f)
	lt.run(cmd)
}

// run runs the query cmd, if any, and hands its page to the table.
func (lt *liveTable) run(cmd tea.Cmd) {
	lt.t.Helper()

	if cmd == nil {
		return
	}

	msg := cmd()
	_, failed := msg.(ErrMsg)
	require.False(lt.t, failed, "query failed: %v", msg)

	lt.m, _ = lt.m.Update(msg)
}

// requireSelected checks the raw line of the top row, and the raw line and
// line of the selected row.
func (lt *liveTable) requireSelected(top, selected int64, line int) {
	lt.t.Helper()

	require.Equal(lt.t, raw(top), lt.m.rows[0].Raw, "top row")
	require.Equal(lt.t, raw(selected), lt.m.rows[lt.m.line].Raw, "selected row")
	require.Equal(lt.t, line, lt.m.line, "line")
}

// times returns n presses of k.
func times(n int, k tea.KeyPressMsg) []tea.KeyPressMsg {
	keys := make([]tea.KeyPressMsg, n)
	for i := range keys {
		keys[i] = k
	}

	return keys
}

var (
	up       = press(tea.KeyUp)
	down     = press(tea.KeyDown)
	pageUp   = press(tea.KeyPgUp)
	pageDown = press(tea.KeyPgDown)
	home     = press(tea.KeyHome)
	end      = press(tea.KeyEnd)
)

func TestSelection(t *testing.T) {
	t.Run("starts on the newest row, following", func(t *testing.T) {
		lt := newLiveTable(t, 20, nil)

		lt.requireSelected(20, 20, 0)
		require.True(t, lt.m.Following())
	})

	t.Run("the arrows", func(t *testing.T) {
		t.Run("move the line until an edge, then scroll",
			func(t *testing.T) {
				lt := newLiveTable(t, 20, nil)

				lt.press(times(3, down)...)
				lt.requireSelected(20, 17, 3)
				require.False(t, lt.m.Following())

				lt.press(times(3, down)...)
				lt.requireSelected(18, 14, 4)

				lt.press(times(4, up)...)
				lt.requireSelected(18, 18, 0)

				lt.press(up)
				lt.requireSelected(19, 19, 0)
			})

		t.Run("stop at the newest row without following", func(t *testing.T) {
			lt := newLiveTable(t, 20, nil)

			lt.press(down)
			lt.press(times(3, up)...)

			lt.requireSelected(20, 20, 0)
			require.False(t, lt.m.Following())
		})

		t.Run("stop at the oldest row", func(t *testing.T) {
			lt := newLiveTable(t, 3, nil)

			lt.press(times(5, down)...)

			lt.requireSelected(3, 1, 2)
		})
	})

	t.Run("the page keys", func(t *testing.T) {
		t.Run("keep the line", func(t *testing.T) {
			lt := newLiveTable(t, 20, nil)

			lt.press(down, down, pageDown)
			lt.requireSelected(15, 13, 2)

			lt.press(pageDown)
			lt.requireSelected(10, 8, 2)

			lt.press(pageUp)
			lt.requireSelected(15, 13, 2)
		})

		t.Run("move the rest of a page at the oldest end",
			func(t *testing.T) {
				lt := newLiveTable(t, 20, nil)

				lt.press(down, down)
				lt.press(times(3, pageDown)...)
				lt.requireSelected(5, 3, 2)

				lt.press(pageDown)
				lt.requireSelected(5, 1, 4)

				lt.press(pageUp)
				lt.requireSelected(10, 6, 4)
			})

		t.Run("move the rest of a page at the newest end, paused",
			func(t *testing.T) {
				lt := newLiveTable(t, 20, nil)

				lt.press(down, down, down, pageUp)

				lt.requireSelected(20, 20, 0)
				require.False(t, lt.m.Following())
			})
	})

	t.Run("End selects the oldest row, Home follows again", func(t *testing.T) {
		lt := newLiveTable(t, 20, nil)

		lt.press(end)
		lt.requireSelected(5, 1, 4)
		require.False(t, lt.m.Following())

		lt.late(21, 210)
		lt.requireSelected(5, 1, 4)

		lt.press(home)
		lt.requireSelected(21, 21, 0)
		require.True(t, lt.m.Following())

		lt.late(22, 220)
		lt.requireSelected(22, 22, 0)
	})

	t.Run("while paused", func(t *testing.T) {
		t.Run("new rows arrive above the screen", func(t *testing.T) {
			lt := newLiveTable(t, 20, nil)

			lt.press(down, up)
			lt.late(21, 210)

			lt.requireSelected(20, 20, 0)

			lt.press(up)
			lt.requireSelected(21, 21, 0)
			require.False(t, lt.m.Following())
		})

		t.Run("a late row above the selection pushes the rows above up",
			func(t *testing.T) {
				lt := newLiveTable(t, 20, nil)

				lt.press(times(7, down)...)
				lt.requireSelected(17, 13, 4)

				// Between rows 14 and 15.
				lt.late(21, 145)
				lt.requireSelected(16, 13, 4)
				require.Equal(t, raw(21), lt.m.rows[2].Raw)
			})

		t.Run("a late row below the selection pushes the rows below down",
			func(t *testing.T) {
				lt := newLiveTable(t, 20, nil)

				lt.press(down, down)
				lt.requireSelected(20, 18, 2)

				// Between rows 17 and 18.
				lt.late(21, 175)
				lt.requireSelected(20, 18, 2)
				require.Equal(t, raw(21), lt.m.rows[3].Raw)
			})
	})

	t.Run("a filter", func(t *testing.T) {
		// Rows whose id is a multiple of 3 have kind m.
		threes := func(id int64) string {
			if id%3 == 0 {
				return "m"
			}

			return "o"
		}
		onlyM := logstore.Match{Field: "kind", Value: "m"}

		t.Run("keeps the selected row when it matches", func(t *testing.T) {
			lt := newLiveTable(t, 20, threes)

			lt.press(times(8, down)...)
			lt.requireSelected(16, 12, 4)

			lt.setFilter(onlyM)

			// Only 15 and 18 are newer matches, so the line can't stay at 4.
			lt.requireSelected(18, 12, 2)
		})

		t.Run("otherwise selects the match below, on the same line",
			func(t *testing.T) {
				// The matches go up to 30, so 4 are newer than 18.
				lt := newLiveTable(t, 30, threes)

				lt.press(times(10, down)...)
				lt.requireSelected(24, 20, 4)

				lt.setFilter(onlyM)

				lt.requireSelected(30, 18, 4)
			})
	})
}
