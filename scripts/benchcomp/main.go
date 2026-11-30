// Command benchcomp compares two files of Go benchmark output, as
// scripts/bench.sh writes them, and writes the comparison as Markdown to
// stdout.
//
// Usage:
//
//	benchcomp [flags] <base.txt> <head.txt>
//
// It compares time and memory per op, with the median and the Mann-Whitney U
// test that benchstat uses. A change counts when its p-value is below -alpha
// and it is at least -threshold percent. The default alpha is lower than
// benchstat's 0.05, because a comparison tests dozens of benchmarks at once,
// and at 0.05 most runs would report a change that is only noise.
//
// With -pr, it also reports on that pull request, in a single comment that it
// edits on each run. It posts the comment only once a change counts. That
// needs GITHUB_TOKEN and GITHUB_REPOSITORY, and reads GITHUB_API_URL when set,
// as GitHub Actions sets them.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"
)

func main() {
	err := run()
	if err != nil {
		fmt.Fprintln(os.Stderr, "benchcomp:", err)
		os.Exit(1)
	}
}

func run() error {
	alpha := flag.Float64(
		"alpha",
		0.01,
		"a change is significant when its p-value is below this",
	)
	threshold := flag.Float64(
		"threshold",
		5,
		"a significant change counts when it is at least this many percent",
	)
	baseRev := flag.String(
		"base-rev",
		"",
		"the base's revision, for the report",
	)
	headRev := flag.String(
		"head-rev",
		"",
		"the head's revision, for the report",
	)
	pr := flag.Int("pr", 0, "also report on this pull request")
	flag.Usage = func() {
		_, _ = fmt.Fprintln(
			flag.CommandLine.Output(),
			"usage: benchcomp [flags] <base.txt> <head.txt>",
		)
		flag.PrintDefaults()
	}
	flag.Parse()

	if flag.NArg() != 2 {
		flag.Usage()
		os.Exit(2)
	}

	base, err := readFile(flag.Arg(0))
	if err != nil {
		return err
	}

	head, err := readFile(flag.Arg(1))
	if err != nil {
		return err
	}

	// A base without benchmarks is a branch that has none yet, but a head
	// without them means that they didn't run.
	if len(head.order) == 0 {
		return errors.New("no benchmarks in " + flag.Arg(1))
	}

	c := compare(base, head, *alpha, *threshold/100)

	var report bytes.Buffer

	err = writeReport(&report, c, revisions{Base: *baseRev, Head: *headRev})
	if err != nil {
		return err
	}

	_, err = os.Stdout.Write(report.Bytes())
	if err != nil {
		return err
	}

	if *pr == 0 {
		return nil
	}

	gh, err := newGitHub(*pr)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	done, err := gh.report(ctx, report.String(), len(c.Changes()) > 0)
	if err != nil {
		return err
	}

	fmt.Fprintln(os.Stderr, "benchcomp:", done)

	return nil
}

// newGitHub returns a client for pull request pr, from the variables that
// GitHub Actions sets.
func newGitHub(pr int) (github, error) {
	g := github{
		client: &http.Client{Timeout: 30 * time.Second},
		api:    os.Getenv("GITHUB_API_URL"),
		repo:   os.Getenv("GITHUB_REPOSITORY"),
		pr:     pr,
		token:  os.Getenv("GITHUB_TOKEN"),
	}

	if g.api == "" {
		g.api = "https://api.github.com"
	}

	if g.repo == "" || g.token == "" {
		return github{}, errors.New(
			"-pr needs GITHUB_REPOSITORY and GITHUB_TOKEN",
		)
	}

	return g, nil
}
