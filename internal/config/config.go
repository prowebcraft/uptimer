// Package config loads application settings from environment variables.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"strconv"
	"time"
)

type Config struct {
	DBDSN               string
	ListenAddr          string
	AdminUser           string
	AdminPassword       string
	AdminPasswordHash   string
	SecretKey           []byte
	MaxConcurrentChecks int
	RetentionDays       int
	Location            *time.Location
	TelegramAPIURL      string
	SecureCookie        bool
	LogLevel            slog.Level
}

func Load() (*Config, error) {
	c := &Config{
		DBDSN:               os.Getenv("DB_DSN"),
		ListenAddr:          env("LISTEN_ADDR", ":8080"),
		AdminUser:           env("ADMIN_USER", "admin"),
		AdminPassword:       os.Getenv("ADMIN_PASSWORD"),
		AdminPasswordHash:   os.Getenv("ADMIN_PASSWORD_HASH"),
		MaxConcurrentChecks: envInt("MAX_CONCURRENT_CHECKS", 20),
		RetentionDays:       envInt("HEARTBEAT_RETENTION_DAYS", 30),
		TelegramAPIURL:      env("TELEGRAM_API_URL", "https://api.telegram.org"),
		SecureCookie:        os.Getenv("SECURE_COOKIE") == "true",
	}
	if c.DBDSN == "" {
		return nil, errors.New("DB_DSN is required (e.g. postgres://user:pass@host:5432/uptimer or user:pass@tcp(host:3306)/uptimer)")
	}
	if c.AdminPassword == "" && c.AdminPasswordHash == "" {
		return nil, errors.New("ADMIN_PASSWORD or ADMIN_PASSWORD_HASH is required")
	}
	if c.MaxConcurrentChecks < 1 {
		c.MaxConcurrentChecks = 1
	}
	if k := os.Getenv("SECRET_KEY"); k != "" {
		c.SecretKey = []byte(k)
	} else {
		b := make([]byte, 32)
		_, _ = rand.Read(b)
		c.SecretKey = []byte(hex.EncodeToString(b))
		slog.Warn("SECRET_KEY is not set: generated a random one, sessions will reset on restart")
	}
	loc, err := time.LoadLocation(env("TZ", "UTC"))
	if err != nil {
		return nil, err
	}
	c.Location = loc
	if err := c.LogLevel.UnmarshalText([]byte(env("LOG_LEVEL", "info"))); err != nil {
		c.LogLevel = slog.LevelInfo
	}
	return c, nil
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}
