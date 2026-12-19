// Package config membaca konfigurasi dari environment (dan file .env untuk pengembangan).
package config

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	// Env: "development" atau "production". Production menolak konfigurasi yang tidak aman.
	Env string
	// Addr alamat listen HTTP, mis. 127.0.0.1:8080 (sama dengan API_URL di apps/web).
	Addr string
	// DatabaseURL DSN PostgreSQL (wajib).
	DatabaseURL string
	// RedisURL redis://… ; kosong = antrean dimatikan (task tetap QUEUED di database).
	RedisURL string
	// InternalToken token layanan internal (AI Engine) untuk /internal/v1. Kosong = rute
	// internal dimatikan. Minimal 32 karakter.
	InternalToken string
	SessionTTL    time.Duration
	// CookieSecure menandai cookie sesi Secure (wajib di production, di balik HTTPS).
	CookieSecure bool
	LogFormat    string // "text" atau "json"
	LogLevel     string
}

func (c Config) Production() bool { return c.Env == "production" }

// Load membaca environment. File .env di direktori kerja dibaca lebih dulu bila ada, tanpa
// menimpa variabel yang sudah diset.
func Load() (Config, error) {
	if err := LoadDotEnv(".env"); err != nil {
		return Config{}, err
	}
	c := Config{
		Env:           get("APP_ENV", "development"),
		Addr:          get("API_ADDR", "127.0.0.1:8080"),
		DatabaseURL:   os.Getenv("DATABASE_URL"),
		RedisURL:      os.Getenv("REDIS_URL"),
		InternalToken: os.Getenv("INTERNAL_SERVICE_TOKEN"),
		LogFormat:     get("LOG_FORMAT", "text"),
		LogLevel:      get("LOG_LEVEL", "info"),
	}
	var err error
	if c.SessionTTL, err = time.ParseDuration(get("SESSION_TTL", "168h")); err != nil || c.SessionTTL < time.Minute {
		return c, fmt.Errorf("SESSION_TTL tidak valid: %q", os.Getenv("SESSION_TTL"))
	}
	if c.CookieSecure, err = strconv.ParseBool(get("COOKIE_SECURE", strconv.FormatBool(c.Production()))); err != nil {
		return c, fmt.Errorf("COOKIE_SECURE harus true/false")
	}
	return c, c.validate()
}

func (c Config) validate() error {
	var errs []error
	if c.Env != "development" && c.Env != "production" {
		errs = append(errs, fmt.Errorf("APP_ENV harus development atau production, bukan %q", c.Env))
	}
	if c.DatabaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL wajib diisi (lihat apps/api/.env.example)"))
	}
	if c.InternalToken != "" && len(c.InternalToken) < 32 {
		errs = append(errs, errors.New("INTERNAL_SERVICE_TOKEN minimal 32 karakter (openssl rand -hex 32)"))
	}
	if c.Production() && !c.CookieSecure {
		errs = append(errs, errors.New("production wajib COOKIE_SECURE=true"))
	}
	return errors.Join(errs...)
}

func get(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

// LoadDotEnv: KEY=VALUE per baris, # komentar, nilai boleh diberi kutip. Variabel yang
// sudah ada di environment tidak ditimpa, jadi deployment selalu menang atas file.
//
// Nilai diambil APA ADANYA: `$` tidak dikembangkan. Karena itu jangan memuat file ini
// dengan `. ./.env` di shell — kata sandi berisi `$@` atau `$x` akan rusak diam-diam.
func LoadDotEnv(path string) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(strings.TrimPrefix(line, "export "), "=")
		if !ok {
			return fmt.Errorf("%s baris %d: harus KEY=VALUE", path, n)
		}
		key, val = strings.TrimSpace(key), strings.TrimSpace(val)
		if len(val) >= 2 && (val[0] == '"' || val[0] == '\'') && val[len(val)-1] == val[0] {
			val = val[1 : len(val)-1]
		}
		if _, exists := os.LookupEnv(key); !exists {
			os.Setenv(key, val)
		}
	}
	return sc.Err()
}
