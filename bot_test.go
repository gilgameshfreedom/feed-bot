package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

type testEnv struct {
	bot    *Bot
	site   *httptest.Server
	pages  map[string]string
	sent   []string
	status int
}

func setup(t *testing.T) *testEnv {
	t.Helper()
	e := &testEnv{pages: map[string]string{}, status: 200}
	e.site = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := e.pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(e.site.Close)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if e.status != 200 {
			fmt.Fprintf(w, `{"ok":false,"error_code":%d,"description":"x"}`, e.status)
			return
		}
		var m struct{ Text string }
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			t.Error(err)
		}
		e.sent = append(e.sent, m.Text)
		fmt.Fprint(w, `{"ok":true,"result":{}}`)
	}))
	t.Cleanup(api.Close)
	store, err := OpenStore(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	e.bot = &Bot{store: store, tg: &Telegram{api.URL, api.Client()}, fetcher: NewFetcher(), chatID: 1}
	return e
}

func rss(from, to int) string {
	var b strings.Builder
	b.WriteString(`<rss version="2.0"><channel><title>Blog</title>`)
	for i := to; i >= from; i-- {
		fmt.Fprintf(&b, `<item><title>Post %d</title><link>/p/%d</link><guid>g%d</guid></item>`, i, i, i)
	}
	return b.String() + `</channel></rss>`
}

func (e *testEnv) say(msg string) string { return e.bot.Handle(context.Background(), 1, msg) }

func TestFeedLifecycle(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.pages["/blog"] = `<html><head><link rel="alternate" type="application/rss+xml" href="/my.xml"></head></html>`
	e.pages["/my.xml"] = rss(1, 3)

	if got := e.say("/add " + e.site.URL + "/blog"); !strings.Contains(got, "Added #1 Blog") {
		t.Fatal(got)
	}
	if got := e.say(e.site.URL + "/blog"); !strings.Contains(got, "Already") {
		t.Fatal(got)
	}
	if n := e.bot.CheckAll(ctx); n != 0 || len(e.sent) != 0 {
		t.Fatalf("existing posts were sent: %v", e.sent)
	}

	e.pages["/my.xml"] = rss(1, 5)
	e.status = 500
	if n := e.bot.CheckAll(ctx); n != 0 {
		t.Fatal("counted failed sends")
	}
	e.status = 200
	if n := e.bot.CheckAll(ctx); n != 2 {
		t.Fatalf("want 2 retried posts, got %d", n)
	}
	if !strings.Contains(e.sent[0], "Post 4") || !strings.Contains(e.sent[1], e.site.URL+"/p/5") {
		t.Fatalf("wrong order or link: %q", e.sent)
	}
	if n := e.bot.CheckAll(ctx); n != 0 {
		t.Fatal("sent twice")
	}

	if got := e.say("/remove 1"); got != "Removed Blog" {
		t.Fatal(got)
	}
	var left int
	if err := e.bot.store.db.QueryRow(`SELECT COUNT(*) FROM entries`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("%d entries left after removal", left)
	}
}

func TestFloodIsCapped(t *testing.T) {
	e := setup(t)
	e.pages["/feed"] = rss(1, 1)
	e.say("/add " + e.site.URL)
	e.pages["/feed"] = rss(1, 41)
	if n := e.bot.CheckAll(context.Background()); n != 10 {
		t.Fatalf("got %d", n)
	}
	if !strings.Contains(e.sent[0], "30 more") || !strings.Contains(e.sent[10], "Post 41") {
		t.Fatalf("%q", e.sent)
	}
}

func TestPageFallback(t *testing.T) {
	e := setup(t)
	page := `<title>News</title><a href="/about">About</a><a href="/news/tag/x">x</a>
		<a href="/news/a">A</a><a href="/news/b">B</a><a href="/news/c">C</a>`
	e.pages["/news"] = page
	if got := e.say("/add " + e.site.URL + "/news"); !strings.Contains(got, "Existing posts: 3") {
		t.Fatal(got)
	}
	e.pages["/news"] = `<a href="/news/d?utm=1"><h3>Fresh</h3><p>Summary</p></a>` + page
	e.bot.CheckAll(context.Background())
	if len(e.sent) != 1 || !strings.Contains(e.sent[0], "\nFresh\n") {
		t.Fatalf("%q", e.sent)
	}
}

func TestFailureAlertOnce(t *testing.T) {
	e := setup(t)
	e.pages["/feed"] = rss(1, 1)
	e.say("/add " + e.site.URL)
	delete(e.pages, "/feed")
	for range 8 {
		e.bot.CheckAll(context.Background())
	}
	if len(e.sent) != 1 || !strings.Contains(e.sent[0], "HTTP 404") {
		t.Fatalf("%q", e.sent)
	}
}

func TestStrangersAreIgnored(t *testing.T) {
	e := setup(t)
	if got := e.bot.Handle(context.Background(), 2, "/list"); got != "" {
		t.Fatal(got)
	}
}

func TestTokenIsNotInErrors(t *testing.T) {
	tg := &Telegram{"http://127.0.0.1:1/botSECRET", http.DefaultClient}
	if err := tg.Send(context.Background(), 1, "x", false); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatal(err)
	}
}

func TestDuplicatesAreRejected(t *testing.T) {
	e := setup(t)
	e.pages["/blog"] = `<link rel="alternate" type="application/rss+xml" href="/my.xml">`
	e.pages["/my.xml"] = rss(1, 5)
	e.pages["/other.xml"] = rss(2, 4)
	e.pages["/different.xml"] = rss(4, 9)
	e.say("/add " + e.site.URL + "/blog")
	for _, path := range []string{"/blog", "/my.xml", "/my.xml/#top", "/other.xml"} {
		if path == "/my.xml/#top" {
			e.pages["/my.xml/"] = rss(1, 5)
		}
		if got := e.say("/add " + e.site.URL + path); !strings.Contains(got, "⚠️ Already following") || !strings.Contains(got, "#1 Blog") {
			t.Errorf("%s: %s", path, got)
		}
	}
	if sites, _ := e.bot.store.Sites(); len(sites) != 1 {
		t.Fatalf("got %d sites", len(sites))
	}
	if got := e.say("/add " + e.site.URL + "/different.xml"); !strings.Contains(got, "Added") {
		t.Fatal(got)
	}
}

func TestCanonical(t *testing.T) {
	for _, u := range []string{"http://example.com/blog", "https://www.example.com/blog/", "https://EXAMPLE.com:443/blog#x"} {
		if got := canonical(u); got != "example.com/blog" {
			t.Errorf("%s -> %s", u, got)
		}
	}
	if canonical("https://example.com/?feed=a") == canonical("https://example.com/?feed=b") {
		t.Error("query is ignored")
	}
}
