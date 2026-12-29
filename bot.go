package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxPerCheck   = 10
	failuresAlert = 5
)

const helpText = `I watch sites and message you when something new is posted.

/add <url> - follow a site (or just send me the link)
/list - show followed sites
/remove <id> - stop following a site
/check - check all sites now`

type Bot struct {
	store   *Store
	tg      *Telegram
	fetcher *Fetcher
	chatID  int64
	polling sync.Mutex
}

func (b *Bot) Run(ctx context.Context, interval time.Duration) {
	if err := b.tg.SetCommands(ctx); err != nil {
		log.Printf("set commands: %v", err)
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	if b.chatID == 0 {
		log.Print("TELEGRAM_CHAT_ID is not set: the bot only replies with the chat ID")
	} else {
		wg.Go(func() {
			for {
				b.CheckAll(ctx)
				if !sleep(ctx, interval) {
					return
				}
			}
		})
	}
	log.Printf("started, checking every %s", interval)

	var offset int64
	for ctx.Err() == nil {
		updates, err := b.tg.Updates(ctx, offset)
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("get updates: %v", err)
				sleep(ctx, 5*time.Second)
			}
			continue
		}
		for _, u := range updates {
			offset = u.ID + 1
			if u.Message == nil {
				continue
			}
			if reply := b.Handle(ctx, u.Message.Chat.ID, u.Message.Text); reply != "" {
				if err := b.tg.Send(ctx, u.Message.Chat.ID, reply, false); err != nil {
					log.Printf("reply: %v", err)
				}
			}
		}
	}
}

func (b *Bot) Handle(ctx context.Context, chatID int64, msg string) string {
	if b.chatID == 0 {
		return fmt.Sprintf("Your chat ID is %d. Set TELEGRAM_CHAT_ID to it and restart the bot.", chatID)
	}
	if chatID != b.chatID {
		return ""
	}
	cmd, arg, _ := strings.Cut(strings.TrimSpace(msg), " ")
	cmd, _, _ = strings.Cut(cmd, "@")
	arg = strings.TrimSpace(arg)
	switch {
	case strings.HasPrefix(msg, "http://"), strings.HasPrefix(msg, "https://"):
		return b.add(ctx, strings.TrimSpace(msg))
	case cmd == "/add":
		return b.add(ctx, arg)
	case cmd == "/list":
		return b.list()
	case cmd == "/remove":
		return b.remove(arg)
	case cmd == "/check":
		n := b.CheckAll(ctx)
		return fmt.Sprintf("Check finished, new posts: %d", n)
	}
	return helpText
}

func (b *Bot) add(ctx context.Context, raw string) string {
	if raw == "" {
		return "Usage: /add https://example.com/blog"
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "That does not look like a web address."
	}
	res, err := b.fetcher.Discover(ctx, raw)
	if err != nil {
		return fmt.Sprintf("Could not add %s: %v", raw, err)
	}
	if dup, err := b.store.FindDuplicate(res); err != nil {
		return b.internal("add", err)
	} else if dup != nil {
		return fmt.Sprintf("⚠️ Already following this site, nothing was added.\n#%d %s\n%s", dup.ID, dup.Title, dup.URL)
	}
	id, err := b.store.AddSite(res)
	if err != nil {
		return b.internal("add", err)
	}
	how := "feed " + res.URL
	if res.Kind == kindPage {
		how = "no feed found, so I watch the links on " + res.URL
	}
	reply := fmt.Sprintf("Added #%d %s\nSource: %s\nExisting posts: %d (not sent)", id, res.Title, how, len(res.Entries))
	if res.Kind == kindFeed && len(res.Entries) > 0 {
		reply += "\nLatest: " + res.Entries[0].Title
	}
	return reply
}

func (b *Bot) list() string {
	sites, err := b.store.Sites()
	if err != nil {
		return b.internal("list", err)
	}
	if len(sites) == 0 {
		return "No sites yet. Send me a link to add one."
	}
	var sb strings.Builder
	for _, s := range sites {
		fmt.Fprintf(&sb, "#%d %s (%s)\n%s\n", s.ID, s.Title, s.Kind, s.URL)
		if s.Failures > 0 {
			fmt.Fprintf(&sb, "⚠️ failed %d times: %s\n", s.Failures, s.LastError)
		}
	}
	return sb.String()
}

func (b *Bot) remove(arg string) string {
	id, err := strconv.ParseInt(strings.TrimPrefix(arg, "#"), 10, 64)
	if err != nil {
		return "Usage: /remove 3 (see /list for the numbers)"
	}
	title, err := b.store.RemoveSite(id)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Sprintf("There is no site #%d", id)
	}
	if err != nil {
		return b.internal("remove", err)
	}
	return "Removed " + title
}

func (b *Bot) internal(op string, err error) string {
	log.Printf("%s: %v", op, err)
	return "Something went wrong, see the bot log."
}

// CheckAll checks every site and returns the number of posts sent.
func (b *Bot) CheckAll(ctx context.Context) int {
	b.polling.Lock()
	defer b.polling.Unlock()
	sites, err := b.store.Sites()
	if err != nil {
		log.Printf("list sites: %v", err)
		return 0
	}
	sent := 0
	for _, s := range sites {
		if ctx.Err() != nil {
			break
		}
		sent += b.checkSite(ctx, s)
	}
	return sent
}

func (b *Bot) checkSite(ctx context.Context, s Site) int {
	res, err := b.fetcher.Check(ctx, s)
	if errors.Is(err, errNotModified) {
		res, err = &Result{ETag: s.ETag, LastModified: s.LastModified}, nil
	}
	if ctx.Err() != nil {
		return 0
	}
	if err != nil {
		log.Printf("check %s: %v", s.URL, err)
		n, dbErr := b.store.SaveFailure(s.ID, err.Error())
		if dbErr != nil {
			log.Printf("save failure %s: %v", s.URL, dbErr)
		} else if n == failuresAlert {
			_ = b.notify(ctx, fmt.Sprintf("⚠️ %s failed %d checks in a row: %v\n%s", s.Title, n, err, s.URL), false)
		}
	} else {
		skipped, err := b.store.SaveCheck(s.ID, res, maxPerCheck)
		if err != nil {
			log.Printf("save %s: %v", s.URL, err)
			return 0
		}
		if skipped > 0 {
			_ = b.notify(ctx, fmt.Sprintf("%s: %d more new posts not shown\n%s", s.Title, skipped, s.URL), false)
		}
	}

	pending, err := b.store.Pending(s.ID)
	if err != nil {
		log.Printf("pending %s: %v", s.URL, err)
		return 0
	}
	sent := 0
	for _, e := range pending {
		err := b.notify(ctx, fmt.Sprintf("📰 %s\n%s\n%s", s.Title, e.Title, e.URL), true)
		var ae *APIError
		rejected := errors.As(err, &ae) && ae.Code == 400
		if err != nil && !rejected {
			break
		}
		if err := b.store.MarkSent(s.ID, e.Key); err != nil {
			log.Printf("mark sent: %v", err)
			break
		}
		if !rejected {
			sent++
		}
	}
	return sent
}

func (b *Bot) notify(ctx context.Context, text string, preview bool) error {
	err := b.tg.Send(ctx, b.chatID, text, preview)
	if err != nil {
		log.Printf("send: %v", err)
	}
	return err
}
