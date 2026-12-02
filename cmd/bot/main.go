package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"herokubot/internal/bot"
	"herokubot/internal/config"
	"herokubot/internal/heroku"
	"herokubot/internal/telegram"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	b := bot.New(telegram.NewClient(cfg.BotToken), heroku.NewClient(), cfg.AllowedUserIDs, cfg.BotToken, cfg.BotAppName)
	log.Println("bot started")
	b.Run(ctx)
	log.Println("bot stopped")
}
