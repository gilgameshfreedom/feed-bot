package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func main() {
	token := os.Getenv("TELEGRAM_BOT_TOKEN")
	if token == "" {
		log.Fatal("TELEGRAM_BOT_TOKEN is not set")
	}
	chatID, err := strconv.ParseInt(env("TELEGRAM_CHAT_ID", "0"), 10, 64)
	if err != nil {
		log.Fatal("TELEGRAM_CHAT_ID must be a number")
	}
	interval, err := time.ParseDuration(env("POLL_INTERVAL", "15m"))
	if err != nil || interval < time.Minute {
		log.Fatal("POLL_INTERVAL must be a duration of at least 1m, for example 15m")
	}
	store, err := OpenStore(env("DB_PATH", "feed-bot.db"))
	if err != nil {
		log.Fatalf("open database: %v", err)
	}
	defer store.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	bot := &Bot{
		store:   store,
		tg:      NewTelegram(token),
		fetcher: NewFetcher(),
		chatID:  chatID,
	}
	bot.Run(ctx, interval)
}
