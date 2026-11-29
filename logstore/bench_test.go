package logstore_test

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/loderunner/logi/ingest"
	"github.com/loderunner/logi/logstore"
	"github.com/loderunner/logi/synth"
)

// benchFields are the fields of the table's columns in the page benchmarks.
var benchFields = []string{"level", "service", "msg", "http.status"}

// loadStore returns a store holding about size bytes of synthetic logs, and
// the number of rows it holds. It goes through ingest, so the rows and their
// columns are the ones a real run stores.
func loadStore(b *testing.B, size int64) (*logstore.Store, int) {
	b.Helper()

	ctx := context.Background()

	var data bytes.Buffer

	err := synth.Write(&data, synth.Options{
		Size:  size,
		Seed:  1,
		Start: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		b.Fatal(err)
	}

	store, err := logstore.Open(ctx, logstore.Options{MemoryLimit: "1GB"})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = store.Close() })

	w, err := store.NewWriter(ctx)
	if err != nil {
		b.Fatal(err)
	}

	var rows int64

	lines := make(chan ingest.Line, 1024)
	go func() { _ = ingest.ReadAll(ctx, bytes.NewReader(data.Bytes()), lines) }()

	err = ingest.Run(ctx, lines, w, ingest.Options{}, func(i ingest.Ingested) {
		rows = i.Rows
	})
	if err != nil {
		b.Fatal(err)
	}

	err = w.Close()
	if err != nil {
		b.Fatal(err)
	}

	return store, int(rows)
}

// BenchmarkPage measures the page queries the table makes as it scrolls, on a
// store of 64 MiB of synthetic logs (about 190,000 rows).
func BenchmarkPage(b *testing.B) {
	ctx := context.Background()
	store, rows := loadStore(b, 64<<20)

	// middle is a cursor halfway down, where a page read with no move scans
	// the most rows that a scrolled table would.
	mid, err := store.Page(ctx, logstore.PageQuery{Move: rows / 2, Limit: 1})
	if err != nil {
		b.Fatal(err)
	}

	middle := mid.From

	benchmarks := []struct {
		name string
		q    logstore.PageQuery
		// empty is true when the page has no rows.
		empty bool
	}{
		{name: "Newest"},
		{name: "Middle", q: logstore.PageQuery{From: middle}},
		{name: "PageDown", q: logstore.PageQuery{From: middle, Move: 50}},
		{name: "PageUp", q: logstore.PageQuery{From: middle, Move: -50}},
		{
			name: "JumpOlder",
			q:    logstore.PageQuery{From: middle, Move: rows / 4},
		},
		{
			name: "JumpNewer",
			q:    logstore.PageQuery{From: middle, Move: -rows / 4},
		},
		{name: "Oldest", q: logstore.PageQuery{Move: rows}},
		{
			name: "MatchCommon",
			q: logstore.PageQuery{
				Filter: logstore.Match{Field: "level", Value: "info"},
			},
		},
		{
			name: "MatchRare",
			q: logstore.PageQuery{
				From:   middle,
				Move:   50,
				Filter: logstore.Match{Field: "level", Value: "error"},
			},
		},
		{
			name: "MatchNone",
			q: logstore.PageQuery{
				Filter: logstore.Match{Field: "service", Value: "missing"},
			},
			empty: true,
		},
	}

	for _, bm := range benchmarks {
		b.Run(bm.name, func(b *testing.B) {
			q := bm.q
			q.Limit = 50
			q.Fields = benchFields

			for b.Loop() {
				page, err := store.Page(ctx, q)
				if err != nil {
					b.Fatal(err)
				}

				if (len(page.Rows) == 0) != bm.empty {
					b.Fatalf("got %d rows", len(page.Rows))
				}
			}
		})
	}
}
