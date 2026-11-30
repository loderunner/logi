package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWriteReport(t *testing.T) {
	read := func(t *testing.T, benches ...bench) series {
		t.Helper()

		s, err := readFile(benchFile(t, "logstore", benches...))
		require.NoError(t, err)

		return s
	}

	report := func(t *testing.T, c comparison, revs revisions) string {
		t.Helper()

		var b strings.Builder
		require.NoError(t, writeReport(&b, c, revs))

		return b.String()
	}

	t.Run("lists the changes, in bold", func(t *testing.T) {
		c := compare(
			read(t, bench{"Page", around(1e6)}),
			read(t, bench{"Page", around(2e6)}),
			0.01,
			0.05,
		)

		got := report(t, c, revisions{
			Base: "c297dc9f00000000000000000000000000000000",
			Head: "feature",
		})

		assert.True(t, strings.HasPrefix(got, marker+"\n"))
		assert.Contains(
			t,
			got,
			"`feature` compared with the base, `c297dc9`, over 10 runs",
		)
		assert.Contains(t, got, "Changes of 5% or more, with p < 0.01:")
		assert.Contains(
			t,
			got,
			"| logstore | `Page-4` | sec/op | 1.000m ± 0% | 2.000m ± 0% "+
				"| **+100.00%** | 0.000 |",
		)
	})

	t.Run("says when nothing changed", func(t *testing.T) {
		c := compare(
			read(t, bench{"Page", around(1e6)}),
			read(t, bench{"Page", around(1e6)}),
			0.01,
			0.05,
		)

		got := report(t, c, revisions{})

		assert.Contains(t, got, "Compared over 10 runs of each side.")
		assert.Contains(t, got, "No change of 5% or more, with p < 0.01.")
		assert.Contains(t, got, "| ~ |")
	})

	t.Run("marks new benchmarks", func(t *testing.T) {
		c := compare(
			read(t),
			read(t, bench{"Page", around(1e6)}),
			0.01,
			0.05,
		)

		got := report(t, c, revisions{})

		assert.Contains(t, got, "| — | 1.000m ± 0% | new |  |")
	})
}
