// Package db membuka pool PostgreSQL dan menjalankan migration.
package db

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// MinServerVersion: gen_random_uuid() bawaan (tanpa pgcrypto) butuh PostgreSQL 13.
const MinServerVersion = 130000

// Options tambahan untuk Connect.
type Options struct {
	// Schema, bila diisi, menjadi search_path koneksi. Dipakai integration test supaya tiap
	// run punya schema sendiri dan bisa berjalan di database bersama tanpa saling ganggu.
	Schema string
}

// Connect membuka pool dan memastikan server bisa dijangkau dan versinya cukup.
func Connect(ctx context.Context, url string, opt Options) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		// Error pgx untuk URL yang rusak memuat URL MENTAH, termasuk kata sandi. Jangan
		// pernah meneruskannya ke log atau terminal.
		return nil, errors.New("DATABASE_URL tidak valid: format postgres://USER:PASS@HOST:PORT/DB?sslmode=… (karakter khusus di kata sandi harus di-URL-encode)")
	}
	if opt.Schema != "" {
		cfg.ConnConfig.RuntimeParams["search_path"] = opt.Schema
	}
	cfg.MaxConnLifetime = time.Hour
	cfg.MaxConnIdleTime = 5 * time.Minute
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var raw string
	if err := pool.QueryRow(pingCtx, "SHOW server_version_num").Scan(&raw); err != nil {
		pool.Close()
		return nil, fmt.Errorf("tidak bisa terhubung ke PostgreSQL (%s): %w", redact(cfg), err)
	}
	if v, _ := strconv.Atoi(raw); v < MinServerVersion {
		pool.Close()
		return nil, fmt.Errorf("PostgreSQL %s terlalu lama: minimal 13", raw)
	}
	return pool, nil
}

// redact menampilkan host/db tanpa kata sandi, untuk pesan error dan log.
func redact(cfg *pgxpool.Config) string {
	c := cfg.ConnConfig
	return fmt.Sprintf("%s@%s:%d/%s", c.User, c.Host, c.Port, c.Database)
}
