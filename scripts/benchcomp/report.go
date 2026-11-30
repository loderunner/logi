package main

import (
	"fmt"
	"io"
	"strings"

	"golang.org/x/perf/benchmath"
	"golang.org/x/perf/benchunit"
)

// marker starts every report, so that a later run finds its comment again. It
// is invisible in the rendered Markdown.
const marker = "<!-- logi-benchmarks -->"

// revisions names the two sides of a comparison in the report. Either can be
// "", and the report then leaves the names out.
type revisions struct {
	Base, Head string
}

// writeReport writes c as Markdown: the significant changes, then every
// benchmark in a collapsed section.
func writeReport(w io.Writer, c comparison, revs revisions) error {
	var b strings.Builder

	b.WriteString(marker + "\n### Benchmarks\n\n")

	if revs.Base != "" && revs.Head != "" {
		fmt.Fprintf(
			&b,
			"`%s` compared with the base, `%s`, over %d runs of each.\n\n",
			short(revs.Head),
			short(revs.Base),
			c.Runs,
		)
	} else {
		fmt.Fprintf(&b, "Compared over %d runs of each side.\n\n", c.Runs)
	}

	settings := fmt.Sprintf(
		"%s or more, with p < %g",
		percent(c.Threshold),
		c.Alpha,
	)

	changes := c.Changes()
	if len(changes) == 0 {
		fmt.Fprintf(&b, "No change of %s.\n\n", settings)
	} else {
		fmt.Fprintf(&b, "Changes of %s:\n\n", settings)
		writeTable(&b, changes, true)
		b.WriteString("\n")
	}

	b.WriteString("<details><summary>All benchmarks</summary>\n\n")
	writeTable(&b, c.Rows, false)
	b.WriteString("\n</details>\n")

	_, err := io.WriteString(w, b.String())

	return err
}

// writeTable writes rows as a Markdown table. With bold, the changes are bold.
func writeTable(b *strings.Builder, rows []row, bold bool) {
	b.WriteString("| Package | Benchmark | Unit | Base | Head | Change | p |\n")
	b.WriteString("|---|---|---|--:|--:|--:|--:|\n")

	for _, r := range rows {
		change := changeCell(r)
		if bold && r.Significant() {
			change = "**" + change + "**"
		}

		p := ""
		if r.Base != nil && r.Head != nil {
			p = fmt.Sprintf("%.3f", r.Cmp.P)
		}

		fmt.Fprintf(
			b,
			"| %s | `%s` | %s | %s | %s | %s | %s |\n",
			r.Pkg,
			r.Name,
			r.Unit,
			summaryCell(r.Base, r.BaseSum, r.Unit),
			summaryCell(r.Head, r.HeadSum, r.Unit),
			change,
			p,
		)
	}
}

// summaryCell formats the median of a side and its confidence interval, as
// benchstat does, or a dash for a side without the benchmark.
func summaryCell(
	s *benchmath.Sample,
	sum benchmath.Summary,
	unit string,
) string {
	if s == nil {
		return "—"
	}

	center := benchunit.Scale(sum.Center, benchunit.ClassOf(unit))

	return center + " ± " + sum.PctRangeString()
}

// changeCell formats the change of r: a percentage when it is significant,
// "~" when it is noise, or what happened to a benchmark that only one side
// has.
func changeCell(r row) string {
	switch {
	case r.Base == nil:
		return "new"
	case r.Head == nil:
		return "removed"
	case !r.Significant():
		return "~"
	default:
		return fmt.Sprintf("%+.2f%%", r.Delta*100)
	}
}

// percent formats a fraction as a percentage, without trailing zeros.
func percent(f float64) string {
	return fmt.Sprintf("%g%%", f*100)
}

// short shortens a commit hash to 7 characters, and leaves any other
// revision, such as a branch name, as it is.
func short(rev string) string {
	if len(rev) == 40 && strings.Trim(rev, "0123456789abcdef") == "" {
		return rev[:7]
	}

	return rev
}
