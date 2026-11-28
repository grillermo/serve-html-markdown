package jobs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"serve-html-markdown/internal/llm"
	"serve-html-markdown/internal/store"
	"serve-html-markdown/internal/video"
)

type fakeArticles struct {
	mu    sync.Mutex
	err   error
	got   []video.Article
	calls int
}

func (f *fakeArticles) Push(_ context.Context, a video.Article) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.got = append(f.got, a)
	return f.err
}

func (e *videoEnv) toArticles(id int64) {
	e.t.Helper()
	must(e.t, store.SetTwitterVideoDestination(ctx, e.pool, id, store.DestinationArticles))
}

func TestCaptionsArticlesDestinationPushesToTheInboxNotRulinky(t *testing.T) {
	e := newVideoEnv(t)
	arts := &fakeArticles{}
	e.deps.Articles = arts
	e.summ.fn = func(context.Context, string) (llm.Summary, error) {
		return llm.Summary{Title: "The Idea", SummaryHTML: "<p>x</p>"}, nil
	}
	v := e.awaiting("https://www.youtube.com/watch?v=KpILHX2D-AA")
	e.toArticles(v.ID)

	must(t, e.captions(v.ID))

	got := e.reload(v.ID)
	if got.Status != "done" || got.RulinkyLinkID != nil || got.HTMLFilename == nil {
		t.Fatalf("got %+v", got)
	}
	if e.rulinky.calls != 0 {
		t.Fatalf("rulinky was called %d times", e.rulinky.calls)
	}
	if arts.calls != 1 {
		t.Fatalf("articles pushed %d times", arts.calls)
	}
	a := arts.got[0]
	if a.EventID != fmt.Sprintf("video_%d", v.ID) || a.Title != "The Idea" || a.HTML != "<p>x</p>" ||
		a.Author != "YouTube" || a.SourceURL != "https://www.youtube.com/watch?v=KpILHX2D-AA" {
		t.Fatalf("pushed %+v", a)
	}
}

func TestCaptionsDefaultDestinationIsRulinky(t *testing.T) {
	e := newVideoEnv(t)
	arts := &fakeArticles{}
	e.deps.Articles = arts
	v := e.awaiting(tweetURL)
	if v.Destination != store.DestinationRulinky {
		t.Fatalf("destination %q", v.Destination)
	}
	must(t, e.captions(v.ID))
	if e.rulinky.calls != 1 || arts.calls != 0 {
		t.Fatalf("rulinky %d articles %d", e.rulinky.calls, arts.calls)
	}
}

func TestCaptionsArticlesFailureFailsTheVideo(t *testing.T) {
	e := newVideoEnv(t)
	e.deps.Articles = &fakeArticles{err: &video.ArticlesInboxError{Message: "articles inbox delivery failed. (HTTP 401)"}}
	v := e.awaiting(tweetURL)
	e.toArticles(v.ID)
	must(t, e.captions(v.ID))
	got := e.reload(v.ID)
	if got.Status != "failed" || got.ErrorDetail == nil || *got.ErrorDetail != "articles inbox delivery failed. (HTTP 401)" {
		t.Fatalf("got %+v detail %v", got, deref(got.ErrorDetail))
	}
}

func TestCaptionsArticlesUnconfiguredFailsTheVideo(t *testing.T) {
	e := newVideoEnv(t)
	e.deps.Articles = NewArticlesPublisher("", "")
	v := e.awaiting(tweetURL)
	e.toArticles(v.ID)
	must(t, e.captions(v.ID))
	got := e.reload(v.ID)
	var cfgErr *video.ArticlesInboxError
	if got.Status != "failed" || !errors.As(e.deps.Articles.Push(ctx, video.Article{}), &cfgErr) {
		t.Fatalf("got %+v", got)
	}
}
