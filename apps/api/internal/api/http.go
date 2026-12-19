// Package api adalah lapisan HTTP (Gin): routing, middleware, dan penerjemahan error.
// Tidak ada aturan bisnis atau SQL di sini; semuanya di package service.
package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/hikmal27/ai-3d-office/apps/api/internal/service"
)

const maxBody = 1 << 20 // 1 MB, sama dengan mock API

func fail(c *gin.Context, status int, code, message string) {
	c.AbortWithStatusJSON(status, gin.H{"error": gin.H{"code": code, "message": message}})
}

// writeErr menerjemahkan error service ke {error:{code,message}}. Error lain (database, bug)
// dicatat lengkap di log tetapi dibalas generik: detail internal tidak bocor ke klien.
func writeErr(c *gin.Context, log *slog.Logger, err error) {
	var se *service.Error
	if errors.As(err, &se) {
		fail(c, se.Status, se.Code, se.Message)
		return
	}
	log.Error("permintaan gagal", "method", c.Request.Method, "path", c.FullPath(), "err", err)
	fail(c, http.StatusInternalServerError, "internal", "kesalahan internal server")
}

// bindJSON membaca body sebagai objek JSON. Body kosong = {}. Tipe yang salah dilaporkan
// per field (400 validation_failed), bukan sebagai "bukan JSON".
func bindJSON(c *gin.Context, dst any) bool {
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxBody))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			fail(c, http.StatusRequestEntityTooLarge, "payload_too_large", "body maksimal 1 MB")
		} else {
			fail(c, http.StatusBadRequest, "invalid_json", "body tidak terbaca")
		}
		return false
	}
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		body = []byte("{}")
	}
	if body[0] != '{' {
		fail(c, http.StatusBadRequest, "invalid_json", "body harus objek JSON")
		return false
	}
	if err := json.Unmarshal(body, dst); err != nil {
		var te *json.UnmarshalTypeError
		if errors.As(err, &te) && te.Field != "" {
			fail(c, http.StatusBadRequest, "validation_failed", te.Field+" bertipe salah")
		} else {
			fail(c, http.StatusBadRequest, "invalid_json", "body harus objek JSON")
		}
		return false
	}
	return true
}

// requireJSON: setiap permintaan yang mengubah data wajib Content-Type application/json.
//
// Ini pertahanan CSRF untuk cookie sesi: form HTML lintas situs tidak bisa mengirim
// application/json, dan fetch lintas situs dengan header itu memicu preflight CORS yang
// tidak pernah kita izinkan. Client frontend selalu mengirim header ini.
func requireJSON() gin.HandlerFunc {
	return func(c *gin.Context) {
		switch c.Request.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			c.Next()
			return
		}
		mt, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
		if err != nil || mt != "application/json" {
			fail(c, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type harus application/json")
			return
		}
		c.Next()
	}
}

func noStore() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Header("X-Content-Type-Options", "nosniff")
		c.Next()
	}
}

func requestLog(log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Next()
		path := c.Request.URL.Path
		// Snapshot dibaca tiap 4 detik oleh setiap tab: hanya dicatat bila gagal.
		if c.Writer.Status() < 400 && strings.HasSuffix(path, "/office/snapshot") {
			return
		}
		log.Info("http", "method", c.Request.Method, "path", path, "status", c.Writer.Status(), "ip", c.ClientIP())
	}
}

func recovery(log *slog.Logger) gin.HandlerFunc {
	return gin.CustomRecovery(func(c *gin.Context, err any) {
		log.Error("panic", "path", c.Request.URL.Path, "err", err)
		fail(c, http.StatusInternalServerError, "internal", "kesalahan internal server")
	})
}
