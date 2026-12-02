package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Config bot ki settings hai, jo environment variables se aati hain.
type Config struct {
	BotToken       string
	AllowedUserIDs map[int64]bool
	BotAppName     string
}

// Load reads configuration from the environment and optional .env file.
func Load() (*Config, error) {
	loadDotEnv(".env")

	token := strings.TrimSpace(os.Getenv("BOT_TOKEN"))
	if token == "" {
		return nil, errors.New("BOT_TOKEN is not set")
	}

	allowed := map[int64]bool{}
	for _, part := range strings.Split(os.Getenv("ALLOWED_USER_IDS"), ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		id, err := strconv.ParseInt(part, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid ID %q in ALLOWED_USER_IDS", part)
		}
		allowed[id] = true
	}
	if len(allowed) == 0 {
		return nil, errors.New("set ALLOWED_USER_IDS to your Telegram user ID; otherwise anyone could use the bot")
	}

	appName := strings.TrimSpace(os.Getenv("BOT_APP_NAME"))
	if appName == "" {
		appName = strings.TrimSpace(os.Getenv("HEROKU_APP_NAME"))
	}
	return &Config{BotToken: token, AllowedUserIDs: allowed, BotAppName: appName}, nil
}

// loadDotEnv parses KEY=VALUE entries without overriding existing environment variables.
func loadDotEnv(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.Trim(strings.TrimSpace(val), `"'`)
		if _, exists := os.LookupEnv(key); !exists {
			os.Setenv(key, val)
		}
	}
}
