package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/varyg1001/github_hooker_bot/internal/bot"
	"github.com/varyg1001/github_hooker_bot/internal/config"
)

func main() {
	log.SetPrefix("github_hooker_bot: ")
	cfg, err := config.Load(".env")
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	app, err := bot.New(ctx, cfg)
	if err != nil {
		log.Fatal(err)
	}
	defer app.Close()
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
