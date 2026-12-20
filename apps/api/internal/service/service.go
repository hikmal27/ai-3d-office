// Package service berisi aturan bisnis dan akses data AI 3D Office.
//
// Setiap fungsi publik yang menyentuh data tenant menerima Actor dan memeriksa
// keanggotaan workspace-nya SEBELUM membaca apa pun (authorize). Tidak ada query data
// tenant tanpa workspace_id. Handler HTTP tidak menyentuh SQL.
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hikmal27/ai-3d-office/apps/api/internal/contract"
)

// Service adalah titik masuk semua operasi.
type Service struct {
	pool       *pgxpool.Pool
	queue      Queue
	log        *slog.Logger
	sessionTTL time.Duration
}

type Options struct {
	Queue      Queue
	Logger     *slog.Logger
	SessionTTL time.Duration
}

func New(pool *pgxpool.Pool, opt Options) *Service {
	if opt.Queue == nil {
		opt.Queue = NopQueue{}
	}
	if opt.Logger == nil {
		opt.Logger = slog.Default()
	}
	if opt.SessionTTL == 0 {
		opt.SessionTTL = 7 * 24 * time.Hour
	}
	return &Service{pool: pool, queue: opt.Queue, log: opt.Logger, sessionTTL: opt.SessionTTL}
}

// Pool untuk health check dan tes.
func (s *Service) Pool() *pgxpool.Pool { return s.pool }

// QueueStatus: "disabled", "ok", atau "error".
func (s *Service) QueueStatus(ctx context.Context) string {
	if !s.queue.Enabled() {
		return "disabled"
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if err := s.queue.Ping(ctx); err != nil {
		return "error"
	}
	return "ok"
}

// ------------------------------------------------------------------ error --

// Error adalah kegagalan yang boleh ditampilkan ke pengguna: {error:{code,message}}.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func newErr(status int, code, format string, args ...any) *Error {
	return &Error{Status: status, Code: code, Message: fmt.Sprintf(format, args...)}
}

func invalid(format string, args ...any) *Error {
	return newErr(http.StatusBadRequest, "validation_failed", format, args...)
}

func forbidden(format string, args ...any) *Error {
	return newErr(http.StatusForbidden, "forbidden", format, args...)
}

// ------------------------------------------------------------------ actor --

// Actor adalah pengguna yang sudah terautentikasi.
type Actor struct {
	UserID string
}

// Role adalah peran RBAC dalam satu workspace. Role agent (orchestrator, qa, …) adalah hal
// lain: label pekerjaan, bukan izin (ADR-005).
type Role string

const (
	RoleOwner  Role = "owner"
	RoleAdmin  Role = "admin"
	RoleMember Role = "member"
	RoleViewer Role = "viewer"
)

var roleRank = map[Role]int{RoleViewer: 1, RoleMember: 2, RoleAdmin: 3, RoleOwner: 4}

func (r Role) Valid() bool         { return roleRank[r] > 0 }
func (r Role) AtLeast(m Role) bool { return roleRank[r] >= roleRank[m] }

var roleVerb = map[Role]string{
	RoleMember: "mengubah data workspace",
	RoleAdmin:  "mengelola agent, persetujuan, dan pengaturan kantor",
	RoleOwner:  "mengelola workspace",
}

type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// authorize memastikan actor anggota workspace dengan peran minimal `min`.
//
// Bukan anggota dibalas 404 dengan notFoundCode yang SAMA dengan resource yang memang tidak
// ada, supaya id milik workspace lain tidak bisa ditebak keberadaannya.
func authorize(ctx context.Context, q querier, a Actor, workspaceID string, min Role, notFoundCode, what string) (Role, error) {
	if !isUUID(workspaceID) {
		return "", newErr(http.StatusNotFound, notFoundCode, "%s tidak ditemukan", what)
	}
	var role Role
	err := q.QueryRow(ctx, `SELECT role FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`, workspaceID, a.UserID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", newErr(http.StatusNotFound, notFoundCode, "%s tidak ditemukan", what)
	}
	if err != nil {
		return "", err
	}
	if !role.AtLeast(min) {
		return role, forbidden("peran %s tidak boleh %s", role, roleVerb[min])
	}
	return role, nil
}

func (s *Service) authorizeWorkspace(ctx context.Context, q querier, a Actor, workspaceID string, min Role) (Role, error) {
	if workspaceID == "" {
		return "", newErr(http.StatusBadRequest, "workspace_required", "workspace_id wajib diisi")
	}
	return authorize(ctx, q, a, workspaceID, min, "workspace_not_found", "workspace")
}

// ---------------------------------------------------------------- helpers --

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func isUUID(s string) bool { return uuidRe.MatchString(s) }

func (s *Service) inTx(ctx context.Context, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.pool, fn)
}

// pgError mengembalikan kode SQLSTATE dan nama constraint, atau "" bila bukan error Postgres.
func pgError(err error) (code, constraint string) {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code, pe.ConstraintName
	}
	return "", ""
}

const (
	pgUniqueViolation     = "23505"
	pgForeignKeyViolation = "23503"
	pgCheckViolation      = "23514"
)

// emit menaikkan last_sequence workspace dan mencatat event-nya, dalam transaksi pemanggil.
// UPDATE pada baris workspace juga menyerialkan perubahan domain per workspace, jadi urutan
// sequence sama dengan urutan commit.
func emit(ctx context.Context, tx pgx.Tx, workspaceID, eventType string, payload any) (int64, error) {
	if !contract.IsEventType(eventType) {
		return 0, fmt.Errorf("tipe event %q tidak ada di kontrak (EVENT_TYPES)", eventType)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	var seq int64
	if err := tx.QueryRow(ctx,
		`UPDATE workspaces SET last_sequence = last_sequence + 1, updated_at = now() WHERE id = $1 RETURNING last_sequence`,
		workspaceID).Scan(&seq); err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx,
		`INSERT INTO agent_events (workspace_id, sequence, event_type, payload) VALUES ($1, $2, $3, $4)`,
		workspaceID, seq, eventType, body)
	return seq, err
}

// ------------------------------------------------------------------ waktu --

// Time diserialisasi seperti Date.prototype.toISOString(): UTC, milidetik, akhiran Z.
type Time struct{ time.Time }

func (t *Time) ScanTimestamptz(v pgtype.Timestamptz) error {
	if !v.Valid {
		return errors.New("timestamp NULL dipindai ke Time non-pointer")
	}
	t.Time = v.Time.UTC()
	return nil
}

func (t Time) MarshalJSON() ([]byte, error) {
	return []byte(`"` + t.UTC().Format("2006-01-02T15:04:05.000Z") + `"`), nil
}

// ---------------------------------------------------------------- opsional --

// Opt membedakan "field tidak dikirim" dari "field dikirim null" pada update parsial.
type Opt[T any] struct {
	Set bool
	Val *T
}

func (o *Opt[T]) UnmarshalJSON(b []byte) error {
	o.Set = true
	if string(b) == "null" {
		o.Val = nil
		return nil
	}
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	o.Val = &v
	return nil
}
