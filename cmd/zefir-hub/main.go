package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"zefir/internal/agent"
	"zefir/internal/checks"
	"zefir/internal/hub"
)

var version = "v0.6.0"

func env(k, d string) string {
	if s := os.Getenv("ZEFIR_" + k); s != "" {
		return s
	}
	return d
}
func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	owner, _ := strconv.ParseInt(env("OWNER", "0"), 10, 64)
	cfg := hub.Config{URL: strings.TrimRight(env("URL", ""), "/"), Listen: env("LISTEN", "127.0.0.1:8787"), Data: env("DATA", "/var/lib/zefir-hub"), Assets: env("ASSETS", "/opt/zefir-hub"), Owner: owner, Telegram: env("BOT_TOKEN", ""), BotName: env("BOT_NAME", ""), Globalping: env("GLOBALPING_TOKEN", ""), Repo: env("REPO", ""), PublicKey: env("PUBLIC_KEY", ""), Version: version}
	if cfg.PublicKey == "" {
		cfg.PublicKey = agent.PublicKey
	}
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	if v := os.Getenv("ZEFIR_EXPECT"); v != "" && v != version {
		log.Fatal("версия не совпала с ожидаемой")
	}
	switch cmd {
	case "version", "--version":
		fmt.Println("Zefir Hub", version)
		return
	case "sync-3x-ui":
		count, err := checks.Sync3XUI(os.Args[2:])
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("Синхронизировано исходящих 3x-ui: %d\n", count)
		return
	case "stage-local":
		if err := hub.StageLocal(cfg, os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	case "supervise":
		if e := hub.Supervise(ctx, cfg); e != nil {
			log.Fatal(e)
		}
		return
	case "demo":
		dir, e := os.MkdirTemp("", "zefir-demo-")
		if e != nil {
			log.Fatal(e)
		}
		cfg = hub.Config{Data: dir, Listen: cfg.Listen, URL: "http://" + cfg.Listen, Version: version, Owner: 1, Demo: true}
	case "serve":
	default:
		fmt.Println("zefir-hub [serve | supervise | demo | version | sync-3x-ui [теги...]]")
		return
	}
	if e := hub.Serve(ctx, cfg); e != nil {
		log.Fatal(e)
	}
}
