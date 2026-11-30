package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// bench is one benchmark's samples, for benchFile.
type bench struct {
	name string
	// ns are the ns/op of each run. Every run allocates 64 B in 2 allocs.
	ns []float64
}

// benchFile writes the output of go test -bench for benches in package pkg,
// and returns its path.
func benchFile(t *testing.T, pkg string, benches ...bench) string {
	t.Helper()

	var b strings.Builder

	fmt.Fprintf(&b, "goos: linux\npkg: example.com/m/%s\n", pkg)

	for _, bm := range benches {
		for _, ns := range bm.ns {
			fmt.Fprintf(
				&b,
				"Benchmark%s-4\t100\t%g ns/op\t%g MB/s\t64 B/op\t2 allocs/op\n",
				bm.name,
				ns,
				1e3/ns,
			)
		}
	}

	b.WriteString("PASS\n")

	name := filepath.Join(t.TempDir(), "bench.txt")
	require.NoError(t, os.WriteFile(name, []byte(b.String()), 0o600))

	return name
}

// around returns ten samples within 1% of ns, with ns as their median.
func around(ns float64) []float64 {
	samples := make([]float64, 10)
	for i := range samples {
		samples[i] = ns * (1 + (float64(i)-4.5)/1000)
	}

	return samples
}

func TestCompare(t *testing.T) {
	read := func(t *testing.T, name string) series {
		t.Helper()

		s, err := readFile(name)
		require.NoError(t, err)

		return s
	}

	base := read(t, benchFile(t, "pkg",
		bench{"Slower", around(100)},
		bench{"Same", around(100)},
		bench{"Little", around(100)},
		bench{"Removed", around(100)},
	))
	head := read(t, benchFile(t, "pkg",
		bench{"Slower", around(150)},
		bench{"Same", around(100)},
		bench{"Little", around(102)},
		bench{"New", around(100)},
	))

	c := compare(base, head, 0.01, 0.05)

	t.Run("compares time and memory, not throughput", func(t *testing.T) {
		var units []string
		for _, r := range c.Rows {
			if r.Name == "Slower-4" {
				units = append(units, r.Unit)
			}
		}

		assert.Equal(t, []string{"sec/op", "B/op", "allocs/op"}, units)
	})

	t.Run("orders rows as head, then base only", func(t *testing.T) {
		var names []string
		for _, r := range c.Rows {
			if r.Unit == "sec/op" {
				names = append(names, r.Name)
			}
		}

		assert.Equal(
			t,
			[]string{"Slower-4", "Same-4", "Little-4", "New-4", "Removed-4"},
			names,
		)
	})

	t.Run("counts only large, significant changes", func(t *testing.T) {
		changes := c.Changes()
		require.Len(t, changes, 1)
		assert.Equal(t, key{"pkg", "Slower-4", "sec/op"}, changes[0].key)
		assert.InDelta(t, 0.5, changes[0].Delta, 1e-9)
	})

	t.Run(
		"a small change is significant but doesn't count",
		func(t *testing.T) {
			for _, r := range c.Rows {
				if r.Name == "Little-4" && r.Unit == "sec/op" {
					assert.True(t, r.Significant())
				}
			}
		},
	)

	t.Run("a benchmark on one side isn't significant", func(t *testing.T) {
		for _, r := range c.Rows {
			if r.Name == "New-4" || r.Name == "Removed-4" {
				assert.False(t, r.Significant(), r.Name)
			}
		}
	})

	t.Run("counts the runs", func(t *testing.T) {
		assert.Equal(t, 10, c.Runs)
	})
}

func TestReadFile(t *testing.T) {
	t.Run("rejects a malformed benchmark line", func(t *testing.T) {
		name := filepath.Join(t.TempDir(), "bench.txt")
		require.NoError(t, os.WriteFile(
			name,
			[]byte("BenchmarkX-4\t100\tfast ns/op\n"),
			0o600,
		))

		_, err := readFile(name)
		require.Error(t, err)
	})

	t.Run("reads a file without benchmarks", func(t *testing.T) {
		s, err := readFile(benchFile(t, "pkg"))
		require.NoError(t, err)
		assert.Empty(t, s.order)
	})
}
