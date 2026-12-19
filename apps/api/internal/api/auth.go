package api

import (
	"crypto/subtle"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/hikmal27/ai-3d-office/apps/api/internal/service"
)

// SessionCookie berisi token sesi. httpOnly: JavaScript halaman tidak bisa membacanya.
const SessionCookie = "aio_session"

const (
	ctxUser  = "aio.user"
	ctxActor = "aio.actor"
)

// sessionToken: cookie, atau "Authorization: Bearer <token>" untuk skrip dan tes.
func sessionToken(c *gin.Context) string {
	if h := c.GetHeader("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
	}
	v, _ := c.Cookie(SessionCookie)
	return v
}

func (h *handlers) requireSession(c *gin.Context) {
	u, a, err := h.svc.Authenticate(c.Request.Context(), sessionToken(c))
	if err != nil {
		writeErr(c, h.log, err)
		return
	}
	c.Set(ctxUser, u)
	c.Set(ctxActor, a)
	c.Next()
}

func actor(c *gin.Context) service.Actor { return c.MustGet(ctxActor).(service.Actor) }

func (h *handlers) setSessionCookie(c *gin.Context, token string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     SessionCookie,
		Value:    token,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   h.cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	})
}

// requireInternalToken melindungi /internal/v1 dengan token layanan (AI Engine).
// Perbandingan waktu-konstan: panjang/isi token tidak bocor lewat waktu balasan.
func requireInternalToken(token string) gin.HandlerFunc {
	want := []byte("Bearer " + token)
	return func(c *gin.Context) {
		got := []byte(c.GetHeader("Authorization"))
		if subtle.ConstantTimeCompare(got, want) != 1 {
			fail(c, http.StatusUnauthorized, "unauthenticated", "token layanan tidak valid")
			return
		}
		c.Next()
	}
}

// ---------------------------------------------------------- rate limit --

// loginLimiter membatasi percobaan login per IP dalam jendela waktu tetap. Di memori proses:
// cukup untuk satu instance (Phase 2–6); multi-instance memindahkannya ke Redis.
type loginLimiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	hits   map[string]*window
}

type window struct {
	start time.Time
	n     int
}

func newLoginLimiter(max int, w time.Duration) *loginLimiter {
	return &loginLimiter{max: max, window: w, hits: map[string]*window{}}
}

// allow mencatat satu percobaan; false bila batas terlampaui, beserta sisa waktu tunggu.
func (l *loginLimiter) allow(key string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.hits) > 10000 {
		for k, w := range l.hits {
			if now.Sub(w.start) > l.window {
				delete(l.hits, k)
			}
		}
	}
	w := l.hits[key]
	if w == nil || now.Sub(w.start) > l.window {
		l.hits[key] = &window{start: now, n: 1}
		return true, 0
	}
	if w.n >= l.max {
		return false, l.window - now.Sub(w.start)
	}
	w.n++
	return true, 0
}
