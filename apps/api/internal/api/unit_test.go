package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestLoginLimiter(t *testing.T) {
	l := newLoginLimiter(3, time.Minute)
	t0 := time.Unix(1000, 0)
	for i := 0; i < 3; i++ {
		if ok, _ := l.allow("ip", t0); !ok {
			t.Fatalf("percobaan %d seharusnya diizinkan", i+1)
		}
	}
	if ok, wait := l.allow("ip", t0.Add(10*time.Second)); ok || wait != 50*time.Second {
		t.Fatalf("percobaan ke-4 harus ditolak dengan sisa 50s, dapat ok=%v wait=%v", ok, wait)
	}
	if ok, _ := l.allow("ip-lain", t0); !ok {
		t.Fatal("kunci lain tidak boleh ikut terkena")
	}
	if ok, _ := l.allow("ip", t0.Add(61*time.Second)); !ok {
		t.Fatal("setelah jendela lewat harus diizinkan lagi")
	}
}

func TestRequireJSON(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(requireJSON())
	r.Any("/x", func(c *gin.Context) { c.Status(204) })
	cases := []struct {
		method, ct string
		want       int
	}{
		{"GET", "", 204},
		{"POST", "application/json", 204},
		{"POST", "application/json; charset=utf-8", 204},
		{"POST", "text/plain", 415},
		{"POST", "application/x-www-form-urlencoded", 415},
		{"PUT", "", 415},
	}
	for _, c := range cases {
		req := httptest.NewRequest(c.method, "/x", strings.NewReader("{}"))
		if c.ct != "" {
			req.Header.Set("Content-Type", c.ct)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != c.want {
			t.Errorf("%s %q → %d, mau %d", c.method, c.ct, w.Code, c.want)
		}
	}
}

func TestInternalToken(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/x", requireInternalToken("rahasia-yang-panjang"), func(c *gin.Context) { c.Status(204) })
	for header, want := range map[string]int{
		"":                            http.StatusUnauthorized,
		"Bearer salah":                http.StatusUnauthorized,
		"rahasia-yang-panjang":        http.StatusUnauthorized,
		"Bearer rahasia-yang-panjang": 204,
	} {
		req := httptest.NewRequest("GET", "/x", nil)
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != want {
			t.Errorf("Authorization %q → %d, mau %d", header, w.Code, want)
		}
	}
}
