package main

import (
	"fmt"
	"math"
	"os"
	"path"
	"slices"

	"golang.org/x/perf/benchfmt"
	"golang.org/x/perf/benchmath"
)

// units are the units compared. The others that benchmarks report, such as
// B/s or lines/s, restate a sec/op and would only repeat its change.
var units = []string{"sec/op", "B/op", "allocs/op"}

// confidence is the confidence level of the intervals around the medians.
const confidence = 0.95

// key names a series of measurements: one unit of one benchmark.
type key struct {
	// Pkg is the last element of the benchmark's package path.
	Pkg string
	// Name is the full benchmark name, such as "Page/Newest-4".
	Name string
	Unit string
}

// row compares one series between the base and the head.
type row struct {
	key
	// Base and Head summarize each side. A side without the benchmark has a
	// nil sample.
	Base, Head *benchmath.Sample
	// BaseSum and HeadSum are the medians and their confidence intervals.
	BaseSum, HeadSum benchmath.Summary
	// Cmp is the test of whether the two sides differ. It is only set when
	// both sides have the benchmark.
	Cmp benchmath.Comparison
	// Delta is the change from the base median to the head median, as a
	// fraction: 0.25 is 25% more.
	Delta float64
}

// Significant reports whether the sides differ, at the alpha of the
// comparison.
func (r row) Significant() bool {
	return r.Base != nil && r.Head != nil && r.Cmp.P < r.Cmp.Alpha
}

// comparison is the result of comparing two benchmark files.
type comparison struct {
	Rows []row
	// Runs is the largest number of samples of a series on either side.
	Runs int
	// Alpha and Threshold are the settings that made a change, in Changes.
	Alpha     float64
	Threshold float64
}

// Changes returns the rows that changed significantly by Threshold or more.
func (c comparison) Changes() []row {
	var changes []row

	for _, r := range c.Rows {
		if r.Significant() && math.Abs(r.Delta) >= c.Threshold {
			changes = append(changes, r)
		}
	}

	return changes
}

// series holds the measurements of a benchmark file, in the order they first
// appear.
type series struct {
	order  []key
	values map[key][]float64
}

// readFile reads the measurements in units from a file of benchmark output.
func readFile(name string) (series, error) {
	f, err := os.Open(name)
	if err != nil {
		return series{}, err
	}
	defer func() { _ = f.Close() }()

	s := series{values: make(map[key][]float64)}
	r := benchfmt.NewReader(f, name)

	for r.Scan() {
		var res *benchfmt.Result

		switch rec := r.Result().(type) {
		case *benchfmt.SyntaxError:
			return series{}, rec
		case *benchfmt.Result:
			res = rec
		default:
			continue
		}

		for _, v := range res.Values {
			if !slices.Contains(units, v.Unit) {
				continue
			}

			k := key{
				Pkg:  path.Base(res.GetConfig("pkg")),
				Name: res.Name.String(),
				Unit: v.Unit,
			}

			_, seen := s.values[k]
			if !seen {
				s.order = append(s.order, k)
			}

			s.values[k] = append(s.values[k], v.Value)
		}
	}

	err = r.Err()
	if err != nil {
		return series{}, fmt.Errorf("read %s: %w", name, err)
	}

	return s, nil
}

// compare compares the series of two benchmark files. A change is significant
// when its p-value is below alpha, and it counts in Changes when it is also
// threshold or more, as a fraction. The rows follow the order of head, then
// the series that only base has.
func compare(base, head series, alpha, threshold float64) comparison {
	thresholds := benchmath.DefaultThresholds
	thresholds.CompareAlpha = alpha

	sample := func(values []float64) *benchmath.Sample {
		if values == nil {
			return nil
		}

		return benchmath.NewSample(values, &thresholds)
	}

	c := comparison{Alpha: alpha, Threshold: threshold}

	keys := slices.Clone(head.order)
	for _, k := range base.order {
		_, inHead := head.values[k]
		if !inHead {
			keys = append(keys, k)
		}
	}

	for _, k := range keys {
		r := row{
			key:  k,
			Base: sample(base.values[k]),
			Head: sample(head.values[k]),
		}

		c.Runs = max(c.Runs, len(base.values[k]), len(head.values[k]))

		if r.Base != nil {
			r.BaseSum = benchmath.AssumeNothing.Summary(r.Base, confidence)
		}

		if r.Head != nil {
			r.HeadSum = benchmath.AssumeNothing.Summary(r.Head, confidence)
		}

		if r.Base != nil && r.Head != nil {
			r.Cmp = benchmath.AssumeNothing.Compare(r.Base, r.Head)
			if r.BaseSum.Center != 0 {
				r.Delta = r.HeadSum.Center/r.BaseSum.Center - 1
			}
		}

		c.Rows = append(c.Rows, r)
	}

	return c
}
