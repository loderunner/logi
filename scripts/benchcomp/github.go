package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// botLogin is the author of the comments that GitHub Actions' token writes.
const botLogin = "github-actions[bot]"

// github calls the GitHub REST API for one pull request.
type github struct {
	client *http.Client
	// api is the API's root URL, such as https://api.github.com.
	api string
	// repo is the repository, as owner/name.
	repo  string
	pr    int
	token string
}

type comment struct {
	ID   int64  `json:"id"`
	Body string `json:"body"`
	User struct {
		Login string `json:"login"`
	} `json:"user"`
}

// report puts body in the pull request's benchmark comment. It edits the
// comment when there is one, so that a pull request has a single comment
// however many times it is pushed, and a comment that reported a change says
// when the change has gone. Without a comment, it posts one only when changed
// is true. It returns what it did, for the log.
func (g github) report(
	ctx context.Context,
	body string,
	changed bool,
) (string, error) {
	id, err := g.findComment(ctx)
	if err != nil {
		return "", err
	}

	payload := map[string]string{"body": body}

	switch {
	case id != 0:
		path := fmt.Sprintf("/repos/%s/issues/comments/%d", g.repo, id)

		err = g.call(ctx, http.MethodPatch, path, payload, nil)
		if err != nil {
			return "", fmt.Errorf("edit comment %d: %w", id, err)
		}

		return fmt.Sprintf("edited comment %d", id), nil
	case changed:
		path := fmt.Sprintf("/repos/%s/issues/%d/comments", g.repo, g.pr)

		var posted comment

		err = g.call(ctx, http.MethodPost, path, payload, &posted)
		if err != nil {
			return "", fmt.Errorf("post comment: %w", err)
		}

		return fmt.Sprintf("posted comment %d", posted.ID), nil
	default:
		return "no change and no comment, so posted nothing", nil
	}
}

// findComment returns the id of the oldest benchmark comment on the pull
// request, or 0 when there is none.
func (g github) findComment(ctx context.Context) (int64, error) {
	const perPage = 100

	for page := 1; ; page++ {
		path := fmt.Sprintf(
			"/repos/%s/issues/%d/comments?per_page=%d&page=%d",
			g.repo,
			g.pr,
			perPage,
			page,
		)

		var comments []comment

		err := g.call(ctx, http.MethodGet, path, nil, &comments)
		if err != nil {
			return 0, fmt.Errorf("list comments: %w", err)
		}

		for _, c := range comments {
			if c.User.Login == botLogin && strings.HasPrefix(c.Body, marker) {
				return c.ID, nil
			}
		}

		// GitHub may serve fewer than perPage, so only an empty page is the
		// end.
		if len(comments) == 0 {
			return 0, nil
		}
	}
}

// call sends a request with in as its JSON body, unless in is nil, and decodes
// the JSON response into out, unless out is nil.
func (g github) call(
	ctx context.Context,
	method, path string,
	in, out any,
) error {
	var body io.Reader

	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("encode request: %w", err)
		}

		body = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, method, g.api+path, body)
	if err != nil {
		return err
	}

	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+g.token)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := g.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
		return fmt.Errorf("%s %s: %s: %s", method, path, resp.Status, msg)
	}

	if out == nil {
		return nil
	}

	err = json.UnmarshalRead(resp.Body, out)
	if err != nil {
		return fmt.Errorf("decode response: %w", err)
	}

	return nil
}
