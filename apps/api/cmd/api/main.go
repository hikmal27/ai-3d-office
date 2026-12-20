// Command api adalah Go API AI 3D Office.
//
//	api serve      jalankan server HTTP (default)
//	api migrate    terapkan migration database
//	api seed       admin + workspace demo + 7 agent (+ tugas contoh)
//	api user add   tambah pengguna dan jadikan anggota workspace
//
// Konfigurasi dari environment atau file .env (lihat .env.example).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/hikmal27/ai-3d-office/apps/api/internal/api"
	"github.com/hikmal27/ai-3d-office/apps/api/internal/config"
	"github.com/hikmal27/ai-3d-office/apps/api/internal/db"
	"github.com/hikmal27/ai-3d-office/apps/api/internal/queue"
	"github.com/hikmal27/ai-3d-office/apps/api/internal/service"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log := newLogger(cfg)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch cmd {
	case "serve":
		return serve(ctx, cfg, log)
	case "migrate":
		return migrate(ctx, cfg, log)
	case "seed":
		return seed(ctx, cfg, log, args)
	case "user":
		if len(args) == 0 || args[0] != "add" {
			return errors.New("pemakaian: api user add -email … -name … [-workspace demo -role member]")
		}
		return addUser(ctx, cfg, log, args[1:])
	default:
		return fmt.Errorf("perintah tidak dikenal %q (serve, migrate, seed, user add)", cmd)
	}
}

func newLogger(cfg config.Config) *slog.Logger {
	var level slog.Level
	_ = level.UnmarshalText([]byte(cfg.LogLevel))
	opts := &slog.HandlerOptions{Level: level}
	if cfg.LogFormat == "json" {
		return slog.New(slog.NewJSONHandler(os.Stderr, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stderr, opts))
}

func openService(ctx context.Context, cfg config.Config, log *slog.Logger) (*service.Service, func(), error) {
	pool, err := db.Connect(ctx, cfg.DatabaseURL, db.Options{})
	if err != nil {
		return nil, nil, err
	}
	closers := []func(){pool.Close}
	var q service.Queue = service.NopQueue{}
	if cfg.RedisURL != "" {
		r, err := queue.NewRedis(cfg.RedisURL)
		if err != nil {
			pool.Close()
			return nil, nil, err
		}
		q = r
		closers = append(closers, func() { _ = r.Close() })
	}
	svc := service.New(pool, service.Options{Queue: q, Logger: log, SessionTTL: cfg.SessionTTL})
	return svc, func() {
		for i := len(closers) - 1; i >= 0; i-- {
			closers[i]()
		}
	}, nil
}

func serve(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	svc, closeAll, err := openService(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer closeAll()

	// Server menolak berjalan di atas skema yang belum dimigrasi, daripada gagal di tengah
	// permintaan pertama dengan "relation does not exist".
	if pending, err := pendingMigrations(ctx, svc); err != nil {
		return err
	} else if len(pending) > 0 {
		return fmt.Errorf("ada migration yang belum diterapkan (%s): jalankan `api migrate`", strings.Join(pending, ", "))
	}

	if svc.QueueStatus(ctx) == "error" {
		log.Warn("Redis tidak terjangkau: task tetap QUEUED di database sampai antrean tersambung")
	}
	if cfg.InternalToken == "" {
		log.Info("INTERNAL_SERVICE_TOKEN kosong: rute /internal/v1 dimatikan")
	}

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           api.NewRouter(svc, cfg, log),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go purgeSessions(ctx, svc, log)
	go reconcile(ctx, svc, log)

	errc := make(chan error, 1)
	go func() {
		log.Info("API berjalan", "addr", "http://"+cfg.Addr+"/api/v1", "env", cfg.Env)
		errc <- srv.ListenAndServe()
	}()
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		log.Info("berhenti…")
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}

func pendingMigrations(ctx context.Context, svc *service.Service) ([]string, error) {
	migs, err := db.Migrations()
	if err != nil {
		return nil, err
	}
	var exists bool
	if err := svc.Pool().QueryRow(ctx, `SELECT to_regclass('schema_migrations') IS NOT NULL`).Scan(&exists); err != nil {
		return nil, err
	}
	done := map[string]bool{}
	if exists {
		rows, err := svc.Pool().Query(ctx, `SELECT version FROM schema_migrations`)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				return nil, err
			}
			done[v] = true
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	var pending []string
	for _, m := range migs {
		if !done[m.Version] {
			pending = append(pending, m.Version)
		}
	}
	return pending, nil
}

func purgeSessions(ctx context.Context, svc *service.Service, log *slog.Logger) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if n, err := svc.PurgeExpiredSessions(ctx); err != nil {
				log.Warn("pembersihan sesi gagal", "err", err)
			} else if n > 0 {
				log.Info("sesi kedaluwarsa dihapus", "n", n)
			}
		}
	}
}

// reconcile mengirim ulang tugas yang tersangkut tanpa pesan antrean (lihat Service.Reconcile).
func reconcile(ctx context.Context, svc *service.Service, log *slog.Logger) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if n, err := svc.Reconcile(ctx); err != nil {
				log.Warn("reconciler antrean gagal", "err", err)
			} else if n > 0 {
				log.Info("tugas dikirim ulang ke antrean", "n", n)
			}
		}
	}
}

func migrate(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	pool, err := db.Connect(ctx, cfg.DatabaseURL, db.Options{})
	if err != nil {
		return err
	}
	defer pool.Close()
	applied, err := db.Migrate(ctx, pool)
	if err != nil {
		return err
	}
	if len(applied) == 0 {
		log.Info("skema sudah terbaru")
	}
	for _, v := range applied {
		log.Info("migration diterapkan", "version", v)
	}
	return nil
}

func seed(ctx context.Context, cfg config.Config, log *slog.Logger, args []string) error {
	fs := flag.NewFlagSet("seed", flag.ContinueOnError)
	email := fs.String("admin-email", envOr("SEED_ADMIN_EMAIL", "admin@example.com"), "email admin")
	name := fs.String("admin-name", "Admin", "nama admin")
	noDemo := fs.Bool("no-demo-tasks", false, "jangan buat tugas contoh")
	if err := fs.Parse(args); err != nil {
		return err
	}
	svc, closeAll, err := openService(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer closeAll()
	res, err := svc.Seed(ctx, service.SeedOptions{
		AdminEmail:    *email,
		AdminName:     *name,
		AdminPassword: os.Getenv("SEED_ADMIN_PASSWORD"),
		DemoTasks:     !*noDemo,
	})
	if err != nil {
		return err
	}
	log.Info("seed selesai", "workspace", res.WorkspaceID, "workspace_baru", res.WorkspaceCreated,
		"admin_baru", res.AdminCreated, "agent_baru", res.AgentsCreated, "tugas_baru", res.TasksCreated)
	if res.GeneratedPassword != "" {
		// Dicetak ke stdout SEKALI. Tidak disimpan di mana pun selain hash-nya.
		fmt.Printf("\nAdmin dibuat: %s\nKata sandi  : %s\nSimpan sekarang — kata sandi ini tidak akan ditampilkan lagi.\n\n", *email, res.GeneratedPassword)
	}
	return nil
}

func addUser(ctx context.Context, cfg config.Config, log *slog.Logger, args []string) error {
	fs := flag.NewFlagSet("user add", flag.ContinueOnError)
	email := fs.String("email", "", "email (wajib)")
	name := fs.String("name", "", "nama tampilan (wajib)")
	ws := fs.String("workspace", "demo", "slug workspace (kosong = tanpa keanggotaan)")
	role := fs.String("role", "member", "owner, admin, member, atau viewer")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *email == "" || *name == "" {
		return errors.New("-email dan -name wajib diisi")
	}
	pw := os.Getenv("AIO_USER_PASSWORD")
	generated := pw == ""
	if generated {
		pw = service.GeneratePassword()
	}
	svc, closeAll, err := openService(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer closeAll()
	u, err := svc.CreateUser(ctx, service.UserInput{Email: *email, Name: *name, Password: pw, WorkspaceSlug: *ws, Role: service.Role(*role)})
	if err != nil {
		return err
	}
	log.Info("pengguna dibuat", "id", u.ID, "email", u.Email, "workspace", *ws, "role", *role)
	if generated {
		fmt.Printf("\nKata sandi %s: %s\nSimpan sekarang — tidak akan ditampilkan lagi.\n\n", u.Email, pw)
	}
	return nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
