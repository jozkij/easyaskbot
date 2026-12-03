package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
	"strings"
)

const freeRouterModel = "openrouter/free"

const defaultSystemPrompt = `Ты дружелюбный и полезный ассистент в Telegram-чате.
Отвечай на языке вопроса, по делу и без воды.
Можно использовать **жирный**, ` + "`код`" + ` и списки, но не используй таблицы.`

type Config struct {
	TelegramToken string
	OpenRouterKey string
	DefaultModel  string
	SystemPrompt  string
	MaxHistory    int
	AllowedChats  map[int64]bool // группы, где боту можно отвечать
	AllowedUsers  map[int64]bool // люди, которым боту можно отвечать (в личке и в любой группе)
	WebhookURL    string         // если задан — режим webhook, иначе long polling
	WebhookSecret string
	Port          string
}

func loadConfig() (*Config, error) {
	loadDotEnv(".env")

	c := &Config{
		TelegramToken: os.Getenv("TELEGRAM_BOT_TOKEN"),
		OpenRouterKey: os.Getenv("OPENROUTER_API_KEY"),
		DefaultModel:  envOr("DEFAULT_MODEL", freeRouterModel),
		SystemPrompt:  envOr("SYSTEM_PROMPT", defaultSystemPrompt),
		MaxHistory:    12,
		AllowedChats:  map[int64]bool{},
		AllowedUsers:  map[int64]bool{},
		// на Render адрес сервиса приходит сам в RENDER_EXTERNAL_URL
		WebhookURL:    strings.TrimRight(envOr("WEBHOOK_URL", os.Getenv("RENDER_EXTERNAL_URL")), "/"),
		WebhookSecret: os.Getenv("WEBHOOK_SECRET"),
		Port:          os.Getenv("PORT"),
	}
	if c.TelegramToken == "" {
		return nil, fmt.Errorf("TELEGRAM_BOT_TOKEN is required")
	}
	if c.OpenRouterKey == "" {
		return nil, fmt.Errorf("OPENROUTER_API_KEY is required")
	}
	if v := os.Getenv("MAX_HISTORY"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("MAX_HISTORY must be a non-negative integer")
		}
		c.MaxHistory = n
	}
	if err := parseIDs(os.Getenv("ALLOWED_CHAT_IDS"), c.AllowedChats); err != nil {
		return nil, fmt.Errorf("ALLOWED_CHAT_IDS: %w", err)
	}
	if err := parseIDs(os.Getenv("ALLOWED_USER_IDS"), c.AllowedUsers); err != nil {
		return nil, fmt.Errorf("ALLOWED_USER_IDS: %w", err)
	}
	if c.WebhookURL != "" && c.Port == "" {
		c.Port = "8080"
	}
	if c.WebhookURL != "" && c.WebhookSecret == "" {
		// без секрета кто угодно мог бы слать боту поддельные апдейты от твоего имени
		h := sha256.Sum256([]byte("webhook:" + c.TelegramToken))
		c.WebhookSecret = hex.EncodeToString(h[:16])
	}
	return c, nil
}

func parseIDs(v string, into map[int64]bool) error {
	for _, s := range strings.Split(v, ",") {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		id, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return fmt.Errorf("bad id %q", s)
		}
		into[id] = true
	}
	return nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// loadDotEnv подхватывает KEY=VALUE из .env для локального запуска.
// Уже заданные переменные окружения не перезаписываются.
func loadDotEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if _, exists := os.LookupEnv(k); !exists {
			os.Setenv(k, v)
		}
	}
}
