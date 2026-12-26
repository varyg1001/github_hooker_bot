package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/varyg1001/github_hooker_bot/internal/bot"
)

func main() {
	log.SetPrefix("github_hooker_bot: ")
	config, err := bot.LoadConfig(".env")
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	app, err := bot.New(ctx, config)
	if err != nil {
		log.Fatal(err)
	}
	defer app.Close()
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
