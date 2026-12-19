package db

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Kunci advisory: dua proses yang memigrasi bersamaan (dua replika API saat deploy) tidak
// boleh menjalankan migration yang sama dua kali.
const migrateLockKey = 0x41494f4d // "AIOM"

type Migration struct {
	Version  string
	SQL      string
	Checksum string
}

// Migrations mengembalikan migration tertanam, urut versi (nama file 0001_xxx.sql).
func Migrations() ([]Migration, error) {
	names, err := fs.Glob(migrationFS, "migrations/*.sql")
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	out := make([]Migration, 0, len(names))
	for _, n := range names {
		b, err := migrationFS.ReadFile(n)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(b)
		out = append(out, Migration{
			Version:  strings.TrimSuffix(strings.TrimPrefix(n, "migrations/"), ".sql"),
			SQL:      string(b),
			Checksum: hex.EncodeToString(sum[:]),
		})
	}
	return out, nil
}

// Migrate menerapkan migration yang belum diterapkan, masing-masing dalam satu transaksi.
//
// Aman diulang: migration yang sudah tercatat dilewati. Migration yang SUDAH diterapkan lalu
// isinya diubah ditolak (checksum berbeda), karena database yang ada tidak akan pernah
// menerima perubahan itu: buat migration baru, jangan mengedit yang lama.
func Migrate(ctx context.Context, pool *pgxpool.Pool) (applied []string, err error) {
	migs, err := Migrations()
	if err != nil {
		return nil, err
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", migrateLockKey); err != nil {
		return nil, err
	}
	defer conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", migrateLockKey) //nolint:errcheck

	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    text PRIMARY KEY,
		checksum   text NOT NULL,
		applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		return nil, err
	}
	done := map[string]string{}
	rows, err := conn.Query(ctx, "SELECT version, checksum FROM schema_migrations")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var v, c string
		if err := rows.Scan(&v, &c); err != nil {
			return nil, err
		}
		done[v] = c
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for _, m := range migs {
		if sum, ok := done[m.Version]; ok {
			if sum != m.Checksum {
				return applied, fmt.Errorf("migration %s sudah diterapkan tetapi isinya berubah: buat migration baru, jangan edit yang lama", m.Version)
			}
			continue
		}
		err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, m.SQL); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "INSERT INTO schema_migrations (version, checksum) VALUES ($1, $2)", m.Version, m.Checksum)
			return err
		})
		if err != nil {
			return applied, fmt.Errorf("migration %s gagal: %w", m.Version, err)
		}
		applied = append(applied, m.Version)
	}
	return applied, nil
}
