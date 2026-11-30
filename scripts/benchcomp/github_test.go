package main

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeGitHub serves the comment endpoints of one pull request, 42 in o/r.
type fakeGitHub struct {
	mu       sync.Mutex
	comments []comment
	nextID   int64
	// requests lists each request as "METHOD path".
	requests []string
}

func (f *fakeGitHub) add(login, body string) {
	f.nextID++

	c := comment{ID: f.nextID, Body: body}
	c.User.Login = login
	f.comments = append(f.comments, c)
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.requests = append(f.requests, r.Method+" "+r.URL.Path)

	if r.Header.Get("Authorization") != "Bearer secret" {
		http.Error(w, "bad credentials", http.StatusUnauthorized)
		return
	}

	var in struct {
		Body string `json:"body"`
	}

	switch {
	case r.Method == http.MethodGet &&
		r.URL.Path == "/repos/o/r/issues/42/comments":
		// Pages of 2, whatever per_page asks, as GitHub may serve.
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		perPage, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		perPage = min(perPage, 2)
		start := min((page-1)*perPage, len(f.comments))
		end := min(start+perPage, len(f.comments))
		_ = json.MarshalWrite(w, f.comments[start:end])
	case r.Method == http.MethodPost &&
		r.URL.Path == "/repos/o/r/issues/42/comments":
		_ = json.UnmarshalRead(r.Body, &in)
		f.add(botLogin, in.Body)
		_ = json.MarshalWrite(w, f.comments[len(f.comments)-1])
	case r.Method == http.MethodPatch:
		_ = json.UnmarshalRead(r.Body, &in)

		for i := range f.comments {
			path := fmt.Sprintf(
				"/repos/o/r/issues/comments/%d",
				f.comments[i].ID,
			)
			if r.URL.Path == path {
				f.comments[i].Body = in.Body
				_ = json.MarshalWrite(w, f.comments[i])

				return
			}
		}

		http.NotFound(w, r)
	default:
		http.NotFound(w, r)
	}
}

func TestReport(t *testing.T) {
	setup := func(t *testing.T) (*fakeGitHub, github) {
		t.Helper()

		f := &fakeGitHub{}
		srv := httptest.NewServer(f)
		t.Cleanup(srv.Close)

		return f, github{
			client: srv.Client(),
			api:    srv.URL,
			repo:   "o/r",
			pr:     42,
			token:  "secret",
		}
	}

	ctx := t.Context()
	body := marker + "\nnew report"

	t.Run("posts nothing when nothing changed", func(t *testing.T) {
		f, g := setup(t)

		_, err := g.report(ctx, body, false)
		require.NoError(t, err)
		assert.Empty(t, f.comments)
	})

	t.Run("posts a comment for a change", func(t *testing.T) {
		f, g := setup(t)

		_, err := g.report(ctx, body, true)
		require.NoError(t, err)
		require.Len(t, f.comments, 1)
		assert.Equal(t, body, f.comments[0].Body)
	})

	t.Run("edits its comment on a later page", func(t *testing.T) {
		f, g := setup(t)
		f.add("someone", "looks good")
		f.add("someone", marker+" quoted by a person")
		f.add(botLogin, "another bot comment")
		f.add(botLogin, marker+"\nold report")

		_, err := g.report(ctx, body, true)
		require.NoError(t, err)
		require.Len(t, f.comments, 4)
		assert.Equal(t, marker+" quoted by a person", f.comments[1].Body)
		assert.Equal(t, body, f.comments[3].Body)
		assert.Contains(
			t,
			f.requests,
			"PATCH /repos/o/r/issues/comments/4",
		)
	})

	t.Run("edits its comment when the change is gone", func(t *testing.T) {
		f, g := setup(t)
		f.add(botLogin, marker+"\nold report")

		_, err := g.report(ctx, body, false)
		require.NoError(t, err)
		require.Len(t, f.comments, 1)
		assert.Equal(t, body, f.comments[0].Body)
	})

	t.Run("reports an API error", func(t *testing.T) {
		_, g := setup(t)
		g.token = "wrong"

		_, err := g.report(ctx, body, true)
		require.ErrorContains(t, err, "401")
	})
}
