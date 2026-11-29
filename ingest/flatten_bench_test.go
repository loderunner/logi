package ingest

import (
	"bytes"
	"testing"
	"time"

	"github.com/loderunner/logi/synth"
)

// BenchmarkFlatten measures parsing and flattening alone, on 1 MiB of
// synthetic logs per iteration.
func BenchmarkFlatten(b *testing.B) {
	var data bytes.Buffer

	err := synth.Write(&data, synth.Options{
		Size:  1 << 20,
		Seed:  1,
		Start: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		b.Fatal(err)
	}

	lines := bytes.Split(
		bytes.TrimSuffix(data.Bytes(), []byte("\n")),
		[]byte("\n"),
	)
	f := newFlattener()

	b.SetBytes(int64(data.Len()))

	for b.Loop() {
		for _, line := range lines {
			f.flatten(line)
		}
	}
}
