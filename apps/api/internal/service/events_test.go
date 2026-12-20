package service

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/hikmal27/ai-3d-office/apps/api/internal/contract"
)

// Setiap emit(..., "tipe", ...) di kode Go harus memakai tipe dari kontrak (EVENT_TYPES di
// TypeScript). emit() juga menolaknya saat runtime; tes ini menangkapnya sebelum dijalankan.
func TestEmittedEventTypesAreInContract(t *testing.T) {
	re := regexp.MustCompile(`emit\(ctx, tx, [^,]+, "([a-z_]+\.[a-z_]+)"`)
	files, _ := filepath.Glob("*.go")
	seen := map[string]bool{}
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(src), -1) {
			seen[m[1]] = true
		}
	}
	// Event turunan transisi ditulis lewat peta, bukan literal di emit().
	for _, d := range []string{"task.review_requested", "task.completed", "task.failed"} {
		seen[d] = true
	}
	if len(seen) < 10 {
		t.Fatalf("terlalu sedikit emit ditemukan (%d): pola regex usang?", len(seen))
	}
	for typ := range seen {
		if !contract.IsEventType(typ) {
			t.Errorf("event %q dipancarkan tetapi tidak ada di EVENT_TYPES", typ)
		}
	}
}
