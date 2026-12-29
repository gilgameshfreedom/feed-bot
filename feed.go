package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/mmcdole/gofeed"
	"golang.org/x/net/html"
)

const (
	kindFeed = "feed"
	kindPage = "page"
	maxBody  = 20 << 20
	minLinks = 3
)

var errNotModified = errors.New("not modified")

type Result struct {
	URL          string
	Kind         string
	Title        string
	ETag         string
	LastModified string
	Entries      []Entry
}

type Fetcher struct{ client *http.Client }

func NewFetcher() *Fetcher {
	return &Fetcher{&http.Client{Timeout: 30 * time.Second}}
}

type response struct {
	url    *url.URL
	body   []byte
	header http.Header
}

func (f *Fetcher) get(ctx context.Context, rawURL, etag, lastModified string) (*response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; feed-bot/1.0)")
	req.Header.Set("Accept", "application/rss+xml, application/atom+xml, application/xml;q=0.9, text/html;q=0.8, */*;q=0.5")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if lastModified != "" {
		req.Header.Set("If-Modified-Since", lastModified)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		return nil, errNotModified
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxBody {
		return nil, errors.New("response is too large")
	}
	return &response{resp.Request.URL, body, resp.Header}, nil
}

// Check fetches a followed site again.
func (f *Fetcher) Check(ctx context.Context, s Site) (*Result, error) {
	r, err := f.get(ctx, s.URL, s.ETag, s.LastModified)
	if err != nil {
		return nil, err
	}
	if s.Kind == kindFeed {
		return parseFeed(r)
	}
	return parsePage(r)
}

// Discover finds the feed behind a URL, or falls back to watching links on the page.
func (f *Fetcher) Discover(ctx context.Context, rawURL string) (*Result, error) {
	base, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	page, pageErr := f.get(ctx, rawURL, "", "")
	var candidates []string
	if pageErr == nil {
		if res, err := parseFeed(page); err == nil {
			res.URL = page.url.String()
			return res, nil
		}
		base = page.url
		candidates = feedLinks(page)
	}
	candidates = append(candidates, guessFeeds(base)...)

	tried := map[string]bool{}
	for _, c := range candidates {
		if tried[c] {
			continue
		}
		tried[c] = true
		r, err := f.get(ctx, c, "", "")
		if err != nil {
			continue
		}
		if res, err := parseFeed(r); err == nil && len(res.Entries) > 0 {
			res.URL = r.url.String()
			return res, nil
		}
	}
	if pageErr != nil {
		return nil, fmt.Errorf("no feed found, and the page could not be loaded: %w", pageErr)
	}
	res, err := parsePage(page)
	if err != nil {
		return nil, err
	}
	res.URL = page.url.String()
	return res, nil
}

func guessFeeds(base *url.URL) []string {
	names := []string{"rss.xml", "feed.xml", "atom.xml", "index.xml", "feed", "rss"}
	root := base.Scheme + "://" + base.Host + "/"
	dirs := []string{root}
	if p := strings.Trim(base.Path, "/"); p != "" {
		dirs = []string{root + p + "/", root}
	}
	var out []string
	for _, d := range dirs {
		for _, n := range names {
			out = append(out, d+n)
		}
	}
	return out
}

func parseFeed(r *response) (*Result, error) {
	feed, err := gofeed.NewParser().Parse(bytes.NewReader(r.body))
	if err != nil {
		return nil, err
	}
	res := newResult(r, kindFeed, feed.Title)
	items := feed.Items
	sort.SliceStable(items, func(i, j int) bool {
		a, b := published(items[i]), published(items[j])
		return a != nil && b != nil && a.After(*b)
	})
	for _, it := range items {
		link := it.Link
		if u, err := r.url.Parse(strings.TrimSpace(link)); err == nil && link != "" {
			link = u.String()
		}
		key := it.GUID
		if key == "" {
			key = link
		}
		if key == "" {
			key = it.Title
		}
		if key == "" {
			continue
		}
		title := clean(it.Title)
		if title == "" {
			title = "(untitled)"
		}
		res.Entries = append(res.Entries, Entry{Key: key, Title: title, URL: link})
	}
	return res, nil
}

func published(it *gofeed.Item) *time.Time {
	if it.PublishedParsed != nil {
		return it.PublishedParsed
	}
	return it.UpdatedParsed
}

func newResult(r *response, kind, title string) *Result {
	title = clean(title)
	if title == "" {
		title = r.url.Host
	}
	return &Result{
		Kind: kind, Title: title,
		ETag: r.header.Get("ETag"), LastModified: r.header.Get("Last-Modified"),
	}
}

func feedLinks(r *response) []string {
	doc, err := html.Parse(bytes.NewReader(r.body))
	if err != nil {
		return nil
	}
	var out []string
	for n := range doc.Descendants() {
		if n.Type != html.ElementNode || n.Data != "link" || !strings.Contains(strings.ToLower(attr(n, "rel")), "alternate") {
			continue
		}
		t := strings.ToLower(attr(n, "type"))
		if !strings.Contains(t, "rss") && !strings.Contains(t, "atom") {
			continue
		}
		href := attr(n, "href")
		if href == "" || strings.Contains(strings.ToLower(href+attr(n, "title")), "comments") {
			continue
		}
		if u, err := r.url.Parse(href); err == nil {
			out = append(out, u.String())
		}
	}
	return out
}

func parsePage(r *response) (*Result, error) {
	doc, err := html.Parse(bytes.NewReader(r.body))
	if err != nil {
		return nil, err
	}
	prefix := strings.TrimRight(r.url.Path, "/") + "/"
	var title string
	var entries []Entry
	index := map[string]int{}
	for n := range doc.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		if n.Data == "title" && title == "" {
			title = text(n)
		}
		if n.Data != "a" {
			continue
		}
		u, err := r.url.Parse(strings.TrimSpace(attr(n, "href")))
		if err != nil || u.Host != r.url.Host || !isArticle(u.Path, prefix) {
			continue
		}
		u.RawQuery, u.Fragment = "", ""
		link, label := u.String(), linkTitle(n)
		key := strings.TrimRight(link, "/")
		if i, ok := index[key]; ok {
			if len(entries[i].Title) < len(label) {
				entries[i].Title = label
			}
			continue
		}
		index[key] = len(entries)
		entries = append(entries, Entry{Key: key, Title: label, URL: link})
	}
	if len(entries) < minLinks {
		return nil, fmt.Errorf("no feed found, and only %d article links under %s (the page may need JavaScript)", len(entries), prefix)
	}
	for i := range entries {
		if entries[i].Title == "" {
			entries[i].Title = entries[i].URL
		}
	}
	res := newResult(r, kindPage, title)
	res.Entries = entries
	return res, nil
}

func isArticle(path, prefix string) bool {
	rest, ok := strings.CutPrefix(path, prefix)
	rest = strings.Trim(rest, "/")
	if !ok || rest == "" {
		return false
	}
	switch first, _, _ := strings.Cut(rest, "/"); first {
	case "page", "tag", "tags", "category", "categories", "author", "authors", "topic", "topics":
		return false
	}
	return true
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func linkTitle(n *html.Node) string {
	for c := range n.Descendants() {
		if c.Type == html.ElementNode && len(c.Data) == 2 && c.Data[0] == 'h' && c.Data[1] >= '1' && c.Data[1] <= '6' {
			if t := text(c); t != "" {
				return t
			}
		}
	}
	return text(n)
}

func text(n *html.Node) string {
	var b strings.Builder
	for c := range n.Descendants() {
		if c.Type == html.TextNode && c.Parent.Data != "style" && c.Parent.Data != "script" {
			b.WriteString(c.Data + " ")
		}
	}
	return clean(b.String())
}

func clean(s string) string {
	return truncate(strings.Join(strings.Fields(s), " "), 300)
}
