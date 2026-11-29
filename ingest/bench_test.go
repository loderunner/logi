package ingest_test

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/loderunner/logi/ingest"
	"github.com/loderunner/logi/logstore"
	"github.com/loderunner/logi/synth"
)

// BenchmarkIngest measures the whole path a file takes into the store: reading
// lines, flattening them, stamping them and appending them to DuckDB. Each
// iteration ingests the same 16 MiB of synthetic logs into an empty store.
func BenchmarkIngest(b *testing.B) {
	ctx := context.Background()

	var data bytes.Buffer

	err := synth.Write(&data, synth.Options{
		Size:  16 << 20,
		Seed:  1,
		Start: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		b.Fatal(err)
	}

	lines := int64(bytes.Count(data.Bytes(), []byte("\n")))

	b.SetBytes(int64(data.Len()))

	for b.Loop() {
		b.StopTimer()

		store, err := logstore.Open(ctx, logstore.Options{MemoryLimit: "1GB"})
		if err != nil {
			b.Fatal(err)
		}

		w, err := store.NewWriter(ctx)
		if err != nil {
			b.Fatal(err)
		}

		b.StartTimer()

		var rows int64

		ch := make(chan ingest.Line, 1024)
		go func() { _ = ingest.ReadAll(ctx, bytes.NewReader(data.Bytes()), ch) }()

		err = ingest.Run(ctx, ch, w, ingest.Options{}, func(i ingest.Ingested) {
			rows = i.Rows
		})
		if err != nil {
			b.Fatal(err)
		}

		b.StopTimer()

		if rows != lines {
			b.Fatalf("ingested %d rows, want %d", rows, lines)
		}

		err = w.Close()
		if err != nil {
			b.Fatal(err)
		}

		err = store.Close()
		if err != nil {
			b.Fatal(err)
		}

		b.StartTimer()
	}

	b.ReportMetric(
		float64(lines)*float64(b.N)/b.Elapsed().Seconds(),
		"lines/s",
	)
}
