package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	cfg, err := loadConfig()
	if err != nil {
		log.Fatal(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	tg := NewTelegram(cfg.TelegramToken)
	me, err := tg.GetMe(ctx)
	if err != nil {
		log.Fatalf("getMe: %v (проверь TELEGRAM_BOT_TOKEN)", err)
	}
	log.Printf("bot @%s started, default model %s", me.Username, cfg.DefaultModel)
	if len(cfg.AllowedUsers) == 0 && len(cfg.AllowedChats) == 0 {
		log.Printf("WARNING: ALLOWED_USER_IDS и ALLOWED_CHAT_IDS пустые — бот никому не отвечает. Напиши ему /id и добавь свой id.")
	}
	if err := tg.SetMyCommands(ctx, botCommands); err != nil {
		log.Printf("setMyCommands: %v", err)
	}

	bot := NewBot(cfg, tg, NewOpenRouter(cfg.OpenRouterKey), me)

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })

	if cfg.WebhookURL != "" {
		mux.HandleFunc("POST /telegram", func(w http.ResponseWriter, r *http.Request) {
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Telegram-Bot-Api-Secret-Token")), []byte(cfg.WebhookSecret)) != 1 {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			var u Update
			if err := json.NewDecoder(r.Body).Decode(&u); err != nil {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			go bot.HandleUpdate(context.WithoutCancel(ctx), u)
			w.WriteHeader(http.StatusOK)
		})
	}

	var srv *http.Server
	if cfg.Port != "" {
		srv = &http.Server{Addr: ":" + cfg.Port, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		go func() {
			log.Printf("http listening on :%s", cfg.Port)
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Fatalf("http: %v", err)
			}
		}()
	}

	if cfg.WebhookURL != "" {
		if err := tg.SetWebhook(ctx, cfg.WebhookURL+"/telegram", cfg.WebhookSecret); err != nil {
			log.Fatalf("setWebhook: %v", err)
		}
		log.Printf("mode: webhook -> %s/telegram", cfg.WebhookURL)
		<-ctx.Done()
	} else {
		if err := tg.DeleteWebhook(ctx); err != nil {
			log.Printf("deleteWebhook: %v", err)
		}
		log.Printf("mode: long polling")
		poll(ctx, tg, bot)
	}

	if srv != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}
	log.Printf("bye")
}

func poll(ctx context.Context, tg *Telegram, bot *Bot) {
	var offset int64
	for ctx.Err() == nil {
		ups, err := tg.GetUpdates(ctx, offset)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			var tgErr *TGError
			if errors.As(err, &tgErr) && tgErr.Code == 409 {
				log.Printf("getUpdates conflict: бот уже запущен где-то ещё (или стоит webhook)")
			} else {
				log.Printf("getUpdates: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
			continue
		}
		for _, u := range ups {
			offset = u.UpdateID + 1
			go bot.HandleUpdate(ctx, u)
		}
	}
}
