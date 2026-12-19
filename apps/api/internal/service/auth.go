package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"
)

const (
	bcryptCost        = 12
	MinPasswordLength = 10
	maxPasswordLength = 72 // batas bcrypt: byte setelahnya diabaikan diam-diam
)

type User struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
}

// SessionMeta dicatat bersama sesi untuk audit.
type SessionMeta struct {
	UserAgent string
	IP        string
}

var errBadLogin = newErr(http.StatusUnauthorized, "invalid_credentials", "email atau kata sandi salah")

// ErrUnauthenticated: tidak ada sesi yang valid.
var ErrUnauthenticated = newErr(http.StatusUnauthorized, "unauthenticated", "silakan masuk terlebih dahulu")

var (
	dummyHashOnce sync.Once
	dummyHash     []byte
)

// Email yang tidak terdaftar tetap menjalankan bcrypt, supaya waktu balasan tidak
// membedakan "email tidak ada" dari "kata sandi salah".
func burnBcrypt(password string) {
	dummyHashOnce.Do(func() {
		dummyHash, _ = bcrypt.GenerateFromPassword([]byte("kata-sandi-palsu-untuk-waktu"), bcryptCost)
	})
	_ = bcrypt.CompareHashAndPassword(dummyHash, []byte(password))
}

func normalizeEmail(e string) string { return strings.ToLower(strings.TrimSpace(e)) }

func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// Login memeriksa kredensial dan membuat sesi. Token dikembalikan sekali dan hanya hash-nya
// yang disimpan.
func (s *Service) Login(ctx context.Context, email, password string, meta SessionMeta) (User, string, error) {
	email = normalizeEmail(email)
	if email == "" || password == "" || len(password) > maxPasswordLength {
		burnBcrypt(password)
		return User{}, "", errBadLogin
	}
	var u User
	var hash string
	err := s.pool.QueryRow(ctx, `SELECT id, email, display_name, password_hash FROM users WHERE email = $1`, email).
		Scan(&u.ID, &u.Email, &u.DisplayName, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		burnBcrypt(password)
		return User{}, "", errBadLogin
	}
	if err != nil {
		return User{}, "", err
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		return User{}, "", errBadLogin
	}

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return User{}, "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1 AND expires_at <= now()`, u.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx,
			`INSERT INTO sessions (token_hash, user_id, expires_at, user_agent, ip) VALUES ($1, $2, $3, $4, $5)`,
			hashToken(token), u.ID, time.Now().Add(s.sessionTTL), truncate(meta.UserAgent, 300), truncate(meta.IP, 64))
		return err
	})
	if err != nil {
		return User{}, "", err
	}
	return u, token, nil
}

// Authenticate menukar token sesi dengan pengguna dan Actor-nya.
func (s *Service) Authenticate(ctx context.Context, token string) (User, Actor, error) {
	if token == "" || len(token) > 200 {
		return User{}, Actor{}, ErrUnauthenticated
	}
	var u User
	err := s.pool.QueryRow(ctx, `
		SELECT u.id, u.email, u.display_name
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = $1 AND s.expires_at > now()`, hashToken(token)).
		Scan(&u.ID, &u.Email, &u.DisplayName)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, Actor{}, ErrUnauthenticated
	}
	if err != nil {
		return User{}, Actor{}, err
	}
	return u, Actor{UserID: u.ID}, nil
}

// Logout menghapus sesi. Token yang tidak dikenal bukan error: hasil akhirnya sama.
func (s *Service) Logout(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, hashToken(token))
	return err
}

// PurgeExpiredSessions dipanggil berkala oleh server.
func (s *Service) PurgeExpiredSessions(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE expires_at <= now()`)
	return tag.RowsAffected(), err
}

func validatePassword(p string) error {
	if len(p) < MinPasswordLength {
		return invalid("kata sandi minimal %d karakter", MinPasswordLength)
	}
	if len(p) > maxPasswordLength {
		return invalid("kata sandi maksimal %d byte", maxPasswordLength)
	}
	return nil
}

// createUser dipakai seed dan CLI; tidak ada pendaftaran terbuka lewat HTTP.
func createUser(ctx context.Context, q querier, email, name, password string) (User, error) {
	email = normalizeEmail(email)
	if !strings.Contains(email, "@") || len(email) > 254 {
		return User{}, invalid("email tidak valid")
	}
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 80 {
		return User{}, invalid("nama wajib diisi, maksimal 80 karakter")
	}
	if err := validatePassword(password); err != nil {
		return User{}, err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	if err != nil {
		return User{}, err
	}
	u := User{Email: email, DisplayName: name}
	err = q.QueryRow(ctx, `INSERT INTO users (email, display_name, password_hash) VALUES ($1, $2, $3) RETURNING id`,
		email, name, string(hash)).Scan(&u.ID)
	if code, _ := pgError(err); code == pgUniqueViolation {
		return User{}, newErr(http.StatusConflict, "user_exists", "email %s sudah terdaftar", email)
	}
	return u, err
}

// GeneratePassword membuat kata sandi acak untuk seed/CLI saat tidak diberikan.
func GeneratePassword() string {
	raw := make([]byte, 15)
	_, _ = rand.Read(raw)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	// Potongan byte bisa membelah karakter UTF-8; Postgres menolak teks yang tidak valid.
	return strings.ToValidUTF8(s[:n], "")
}
