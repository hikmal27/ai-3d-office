package api_test

// Integration test Go API terhadap PostgreSQL sungguhan.
//
//	TEST_DATABASE_URL=postgres://… go test ./internal/api/ -run TestAPI -v
//
// Tanpa TEST_DATABASE_URL tes ini dilewati. Setiap run membuat SCHEMA sendiri
// (aio_test_<waktu>_<acak>) lalu menghapusnya, jadi aman dijalankan di database bersama dan
// berulang-ulang. Pengguna database butuh hak CREATE pada database itu.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hikmal27/ai-3d-office/apps/api/internal/api"
	"github.com/hikmal27/ai-3d-office/apps/api/internal/config"
	"github.com/hikmal27/ai-3d-office/apps/api/internal/contract"
	"github.com/hikmal27/ai-3d-office/apps/api/internal/db"
	"github.com/hikmal27/ai-3d-office/apps/api/internal/office"
	"github.com/hikmal27/ai-3d-office/apps/api/internal/service"
)

const (
	adminEmail    = "admin@test.local"
	adminPassword = "admin-password-123"
	userPassword  = "user-password-1234"
	internalToken = "token-layanan-internal-untuk-tes-0123456789"
)

type fakeQueue struct {
	mu   sync.Mutex
	sent []service.QueuedTask
}

func (q *fakeQueue) Enabled() bool              { return true }
func (q *fakeQueue) Ping(context.Context) error { return nil }
func (q *fakeQueue) PublishQueued(_ context.Context, t service.QueuedTask) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.sent = append(q.sent, t)
	return nil
}
func (q *fakeQueue) has(taskID string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.ContainsFunc(q.sent, func(t service.QueuedTask) bool { return t.TaskID == taskID })
}

type env struct {
	t     *testing.T
	pool  *pgxpool.Pool
	svc   *service.Service
	queue *fakeQueue
	url   string
}

func setup(t *testing.T) *env {
	// apps/api/.env dibaca dengan pembaca Go (tanpa ekspansi `$` ala shell).
	if err := config.LoadDotEnv("../../.env"); err != nil {
		t.Fatalf("membaca apps/api/.env: %v", err)
	}
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL kosong: integration test dilewati")
	}
	ctx := context.Background()
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	schema := fmt.Sprintf("aio_test_%d_%s", time.Now().Unix(), hex.EncodeToString(b))

	pcfg, err := pgx.ParseConfig(url)
	if err != nil {
		// Jangan cetak err: untuk URL rusak isinya URL mentah beserta kata sandi.
		t.Fatal("TEST_DATABASE_URL tidak valid: format postgres://USER:PASS@HOST:PORT/DB")
	}
	admin, err := pgx.ConnectConfig(ctx, pcfg)
	if err != nil {
		t.Fatalf("koneksi TEST_DATABASE_URL gagal: %v", err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("CREATE SCHEMA gagal (butuh hak CREATE): %v", err)
	}
	pool, err := db.Connect(ctx, url, db.Options{Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		if os.Getenv("TEST_KEEP_SCHEMA") == "" {
			_, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		} else {
			t.Logf("schema dipertahankan: %s", schema)
		}
		_ = admin.Close(context.Background())
	})
	q := &fakeQueue{}
	return &env{t: t, pool: pool, queue: q, url: url,
		svc: service.New(pool, service.Options{Queue: q, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), SessionTTL: time.Hour})}
}

// ------------------------------------------------------------- klien HTTP --

type client struct {
	t     *testing.T
	base  string
	hc    *http.Client
	token string // Bearer untuk /internal/v1
}

func newClient(t *testing.T, base string) *client {
	jar, _ := cookiejar.New(nil)
	return &client{t: t, base: base, hc: &http.Client{Jar: jar}}
}

type resp struct {
	status int
	body   map[string]any
	raw    []byte
}

func (c *client) do(method, path string, body any) resp {
	c.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+path, rd)
	if method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	res, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	out := resp{status: res.StatusCode, raw: raw}
	_ = json.Unmarshal(raw, &out.body)
	return out
}

func (r resp) code() string {
	if e, ok := r.body["error"].(map[string]any); ok {
		s, _ := e["code"].(string)
		return s
	}
	return ""
}

func (r resp) obj(key string) map[string]any { m, _ := r.body[key].(map[string]any); return m }
func (r resp) list(key string) []any         { l, _ := r.body[key].([]any); return l }

func expect(t *testing.T, r resp, status int, code string) {
	t.Helper()
	if r.status != status || (code != "" && r.code() != code) {
		t.Fatalf("mau %d %s, dapat %d %s", status, code, r.status, string(r.raw))
	}
}

func (c *client) login(email, password string) {
	c.t.Helper()
	r := c.do("POST", "/api/v1/auth/login", map[string]string{"email": email, "password": password})
	expect(c.t, r, 200, "")
}

// ------------------------------------------------------------------- tes --

func TestAPI(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	// --- migration & seed dapat diulang dengan aman (DoD Phase 2) ---
	applied, err := db.Migrate(ctx, e.pool)
	if err != nil || len(applied) == 0 {
		t.Fatalf("migration pertama: %v %v", applied, err)
	}
	again, err := db.Migrate(ctx, e.pool)
	if err != nil || len(again) != 0 {
		t.Fatalf("migration kedua harus no-op, dapat %v %v", again, err)
	}
	opt := service.SeedOptions{AdminEmail: adminEmail, AdminPassword: adminPassword, DemoTasks: true}
	first, err := e.svc.Seed(ctx, opt)
	if err != nil || !first.AdminCreated || first.AgentsCreated != 7 || first.TasksCreated != 8 {
		t.Fatalf("seed pertama: %+v %v", first, err)
	}
	second, err := e.svc.Seed(ctx, opt)
	if err != nil || second.AdminCreated || second.AgentsCreated != 0 || second.TasksCreated != 0 || second.WorkspaceCreated {
		t.Fatalf("seed kedua harus no-op: %+v %v", second, err)
	}
	demoWS := first.WorkspaceID

	// Pengguna untuk RBAC dan isolasi.
	mustUser := func(email string, slug string, role service.Role) service.User {
		u, err := e.svc.CreateUser(ctx, service.UserInput{Email: email, Name: email, Password: userPassword, WorkspaceSlug: slug, Role: role})
		if err != nil {
			t.Fatalf("CreateUser %s: %v", email, err)
		}
		return u
	}
	mustUser("member@test.local", "demo", service.RoleMember)
	mustUser("viewer@test.local", "demo", service.RoleViewer)
	outsider := mustUser("outsider@test.local", "", "")
	otherWS, err := e.svc.CreateWorkspace(ctx, "other", "Other Workspace", outsider.ID)
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{Env: "development", SessionTTL: time.Hour, InternalToken: internalToken}
	srv := httptest.NewServer(api.NewRouter(e.svc, cfg, slog.New(slog.NewTextHandler(io.Discard, nil))))
	t.Cleanup(srv.Close)

	anon := newClient(t, srv.URL)
	admin := newClient(t, srv.URL)
	member := newClient(t, srv.URL)
	viewer := newClient(t, srv.URL)
	out := newClient(t, srv.URL)
	internal := newClient(t, srv.URL)
	internal.token = internalToken

	t.Run("health", func(t *testing.T) {
		r := anon.do("GET", "/api/v1/health", nil)
		expect(t, r, 200, "")
		if r.body["database"] != "ok" || r.body["queue"] != "ok" {
			t.Fatalf("health: %s", r.raw)
		}
	})

	t.Run("auth", func(t *testing.T) {
		expect(t, anon.do("GET", "/api/v1/workspaces", nil), 401, "unauthenticated")
		expect(t, anon.do("POST", "/api/v1/auth/login", map[string]string{"email": adminEmail, "password": "salah-salah-salah"}), 401, "invalid_credentials")
		expect(t, anon.do("POST", "/api/v1/auth/login", map[string]string{"email": "tidakada@test.local", "password": "apa-saja-123"}), 401, "invalid_credentials")
		admin.login(strings.ToUpper(adminEmail), adminPassword) // email tidak peka huruf besar
		member.login("member@test.local", userPassword)
		viewer.login("viewer@test.local", userPassword)
		out.login("outsider@test.local", userPassword)
		r := admin.do("GET", "/api/v1/auth/me", nil)
		expect(t, r, 200, "")
		if r.obj("user")["email"] != adminEmail {
			t.Fatalf("me: %s", r.raw)
		}
		// Logout mencabut sesi di server, bukan hanya menghapus cookie.
		tmp := newClient(t, srv.URL)
		tmp.login("member@test.local", userPassword)
		u, _ := http.NewRequest("GET", srv.URL, nil)
		cookies := tmp.hc.Jar.Cookies(u.URL)
		if len(cookies) != 1 || cookies[0].Name != api.SessionCookie {
			t.Fatalf("cookie sesi tidak diset: %v", cookies)
		}
		expect(t, tmp.do("POST", "/api/v1/auth/logout", nil), 200, "")
		replay := newClient(t, srv.URL)
		replay.hc.Jar.SetCookies(u.URL, cookies)
		expect(t, replay.do("GET", "/api/v1/workspaces", nil), 401, "unauthenticated")
	})

	t.Run("csrf: perubahan data wajib application/json", func(t *testing.T) {
		req, _ := http.NewRequest("POST", srv.URL+"/api/v1/tasks", strings.NewReader("title=x"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		res, err := admin.hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 415 {
			t.Fatalf("mau 415, dapat %d", res.StatusCode)
		}
	})

	t.Run("workspaces dan snapshot", func(t *testing.T) {
		r := admin.do("GET", "/api/v1/workspaces", nil)
		expect(t, r, 200, "")
		ws := r.list("workspaces")
		if len(ws) != 1 || ws[0].(map[string]any)["id"] != demoWS || ws[0].(map[string]any)["role"] != "owner" {
			t.Fatalf("admin hanya melihat demo sebagai owner: %s", r.raw)
		}
		snap := admin.do("GET", "/api/v1/office/snapshot?workspace_id="+demoWS, nil)
		expect(t, snap, 200, "")
		agents := snap.list("agents")
		if len(agents) != 7 || len(snap.list("tasks")) != 8 {
			t.Fatalf("snapshot: %d agent, %d tugas", len(agents), len(snap.list("tasks")))
		}
		// Meja = keluaran assignDesks TypeScript untuk 7 agent seed.
		want := contract.DeskFixtures()[0].Expected
		for _, a := range agents {
			m := a.(map[string]any)
			name := m["name"].(string)
			got, _ := m["desk_index"].(float64)
			if want[name] == nil || int(got) != *want[name] {
				t.Errorf("meja %s = %v, mau %v", name, m["desk_index"], want[name])
			}
		}
		// 10 dummy dari roster + slot meja CEO (meja 9) yang tidak punya dummy.
		avatars := snap.list("avatars")
		if len(avatars) != len(contract.Dummies())+1 {
			t.Errorf("avatar %d, mau %d", len(avatars), len(contract.Dummies())+1)
		}
		agentSlots := 0
		for _, a := range avatars {
			if a.(map[string]any)["kind"] == "agent" {
				agentSlots++
			}
		}
		if agentSlots != 7 {
			t.Errorf("slot agent %d, mau 7", agentSlots)
		}
		if snap.obj("health")["level"] != "warn" {
			t.Errorf("health demo (ada BLOCKED & AWAITING_APPROVAL) harus warn: %v", snap.obj("health"))
		}
		// Bentuk waktu seperti toISOString().
		createdAt, _ := snap.obj("workspace")["created_at"].(string)
		if _, err := time.Parse("2006-01-02T15:04:05.000Z", createdAt); err != nil {
			t.Errorf("format waktu %q bukan toISOString: %v", createdAt, err)
		}
		for _, k := range []string{"workspace", "office", "agents", "tasks", "avatars", "health", "last_sequence", "generated_at"} {
			if _, ok := snap.body[k]; !ok {
				t.Errorf("snapshot tanpa field %s", k)
			}
		}
	})

	var taskID string
	t.Run("task: buat, jalankan, aturan transisi", func(t *testing.T) {
		agents := admin.do("GET", "/api/v1/workspaces/"+demoWS+"/agents", nil).list("agents")
		dev := agentID(agents, "developer")
		r := member.do("POST", "/api/v1/tasks", map[string]any{"workspace_id": demoWS, "title": "  Tulis tes  ", "assignee_agent_id": dev, "priority": 3})
		expect(t, r, 201, "")
		task := r.obj("task")
		taskID = task["id"].(string)
		if task["status"] != "PENDING" || task["title"] != "Tulis tes" || task["completed_at"] != nil {
			t.Fatalf("task baru: %s", r.raw)
		}
		expect(t, member.do("POST", "/api/v1/tasks", map[string]any{"workspace_id": demoWS, "title": ""}), 400, "validation_failed")
		expect(t, member.do("POST", "/api/v1/tasks", map[string]any{"workspace_id": demoWS, "title": "x", "priority": "tinggi"}), 400, "validation_failed")
		expect(t, member.do("POST", "/api/v1/tasks", map[string]any{"workspace_id": demoWS, "title": "x", "parent_task_ids": []string{"00000000-0000-0000-0000-000000000000"}}), 400, "validation_failed")

		expect(t, admin.do("POST", "/api/v1/tasks/"+taskID+"/approve", nil), 409, "invalid_transition")
		r = member.do("POST", "/api/v1/tasks/"+taskID+"/execute", nil)
		expect(t, r, 200, "")
		if r.obj("task")["status"] != "QUEUED" || !e.queue.has(taskID) {
			t.Fatalf("execute harus QUEUED dan masuk antrean: %s", r.raw)
		}
		expect(t, member.do("POST", "/api/v1/tasks/"+taskID+"/execute", nil), 409, "invalid_transition")

		// Dengan persetujuan: execute → AWAITING_APPROVAL; member tidak boleh menyetujui.
		r = member.do("POST", "/api/v1/tasks", map[string]any{"workspace_id": demoWS, "title": "Butuh izin", "requires_approval": true, "parent_task_ids": []string{taskID}})
		expect(t, r, 201, "")
		gated := r.obj("task")["id"].(string)
		if p := r.obj("task")["parent_task_ids"].([]any); len(p) != 1 || p[0] != taskID {
			t.Fatalf("parent_task_ids: %v", p)
		}
		r = member.do("POST", "/api/v1/tasks/"+gated+"/execute", nil)
		if r.obj("task")["status"] != "AWAITING_APPROVAL" || e.queue.has(gated) {
			t.Fatalf("harus AWAITING_APPROVAL dan belum masuk antrean: %s", r.raw)
		}
		expect(t, member.do("POST", "/api/v1/tasks/"+gated+"/approve", nil), 403, "forbidden")
		r = admin.do("POST", "/api/v1/tasks/"+gated+"/approve", nil)
		expect(t, r, 200, "")
		if r.obj("task")["status"] != "QUEUED" || !e.queue.has(gated) {
			t.Fatalf("approve harus QUEUED: %s", r.raw)
		}
		var approvals int
		_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM approvals WHERE task_id = $1 AND decision = 'approved'`, gated).Scan(&approvals)
		if approvals != 1 {
			t.Errorf("approval tidak tercatat: %d", approvals)
		}
		r = member.do("POST", "/api/v1/tasks/"+gated+"/cancel", map[string]string{"reason": "tidak jadi"})
		expect(t, r, 200, "")
		expect(t, member.do("POST", "/api/v1/tasks/"+gated+"/cancel", nil), 409, "invalid_transition")
	})

	t.Run("rbac", func(t *testing.T) {
		expect(t, viewer.do("GET", "/api/v1/office/snapshot?workspace_id="+demoWS, nil), 200, "")
		expect(t, viewer.do("GET", "/api/v1/tasks/"+taskID, nil), 200, "")
		expect(t, viewer.do("POST", "/api/v1/tasks", map[string]any{"workspace_id": demoWS, "title": "x"}), 403, "forbidden")
		expect(t, viewer.do("POST", "/api/v1/tasks/"+taskID+"/cancel", nil), 403, "forbidden")
		expect(t, member.do("POST", "/api/v1/agents", map[string]any{"workspace_id": demoWS, "name": "x", "role": "qa", "division": "tech"}), 403, "forbidden")
		expect(t, member.do("PUT", "/api/v1/office?workspace_id="+demoWS, map[string]string{"name": "x"}), 403, "forbidden")
		expect(t, viewer.do("PUT", "/api/v1/office/avatars?workspace_id="+demoWS, map[string]any{"avatars": []any{}}), 403, "forbidden")
	})

	t.Run("isolasi workspace", func(t *testing.T) {
		// Orang luar: workspace dan resource-nya tidak bisa dibedakan dari yang tidak ada.
		expect(t, out.do("GET", "/api/v1/office/snapshot?workspace_id="+demoWS, nil), 404, "workspace_not_found")
		expect(t, out.do("GET", "/api/v1/office/snapshot?workspace_id=00000000-0000-0000-0000-000000000000", nil), 404, "workspace_not_found")
		expect(t, out.do("GET", "/api/v1/tasks/"+taskID, nil), 404, "task_not_found")
		expect(t, out.do("POST", "/api/v1/tasks/"+taskID+"/cancel", nil), 404, "task_not_found")
		expect(t, out.do("GET", "/api/v1/workspaces/"+demoWS+"/agents", nil), 404, "workspace_not_found")
		expect(t, out.do("GET", "/api/v1/tasks/bukan-uuid", nil), 404, "task_not_found")
		r := out.do("GET", "/api/v1/workspaces", nil)
		if ws := r.list("workspaces"); len(ws) != 1 || ws[0].(map[string]any)["id"] != otherWS {
			t.Fatalf("orang luar hanya melihat workspace-nya: %s", r.raw)
		}
		// Agent workspace lain tidak bisa dijadikan penanggung jawab.
		demoAgent := agentID(admin.do("GET", "/api/v1/workspaces/"+demoWS+"/agents", nil).list("agents"), "qa")
		expect(t, out.do("POST", "/api/v1/tasks", map[string]any{"workspace_id": otherWS, "title": "x", "assignee_agent_id": demoAgent}), 400, "validation_failed")
		expect(t, admin.do("POST", "/api/v1/tasks", map[string]any{"workspace_id": otherWS, "title": "x"}), 404, "workspace_not_found")

		// Database sendiri menolak relasi lintas workspace, walau kode aplikasi salah.
		_, err := e.pool.Exec(ctx, `INSERT INTO tasks (workspace_id, title, assignee_agent_id) VALUES ($1, 'bypass', $2)`, otherWS, demoAgent)
		if err == nil || !strings.Contains(err.Error(), "23503") {
			t.Fatalf("FK komposit harus menolak assignee lintas workspace, dapat %v", err)
		}
	})

	t.Run("agent: buat tanpa memindahkan meja", func(t *testing.T) {
		before := deskMap(admin.do("GET", "/api/v1/workspaces/"+demoWS+"/agents", nil).list("agents"))
		r := admin.do("POST", "/api/v1/agents", map[string]any{"workspace_id": demoWS, "name": "designer", "role": "frontend", "division": "content", "runtime": "local"})
		expect(t, r, 201, "")
		desk, _ := r.obj("agent")["desk_index"].(float64)
		d, ok := contract.DeskByIndex(int(desk))
		if !ok || d.Division != "content" {
			t.Fatalf("agent content harus duduk di meja content: %s", r.raw)
		}
		after := deskMap(admin.do("GET", "/api/v1/workspaces/"+demoWS+"/agents", nil).list("agents"))
		for name, v := range before {
			if after[name] != v {
				t.Errorf("agent %s pindah meja %v → %v", name, v, after[name])
			}
		}
		expect(t, admin.do("POST", "/api/v1/agents", map[string]any{"workspace_id": demoWS, "name": "designer", "role": "frontend", "division": "content"}), 409, "agent_exists")
		expect(t, admin.do("POST", "/api/v1/agents", map[string]any{"workspace_id": demoWS, "name": "Bad Name", "role": "frontend", "division": "content"}), 400, "validation_failed")
		expect(t, admin.do("POST", "/api/v1/agents", map[string]any{"workspace_id": demoWS, "name": "x", "role": "pilot", "division": "content"}), 400, "validation_failed")

		id := r.obj("agent")["id"].(string)
		r = admin.do("PUT", "/api/v1/agents/"+id, map[string]any{"display_name": "Desainer", "model": nil})
		expect(t, r, 200, "")
		if r.obj("agent")["display_name"] != "Desainer" || r.obj("agent")["runtime"] != "local" {
			t.Fatalf("update parsial: %s", r.raw)
		}
		expect(t, admin.do("PUT", "/api/v1/agents/"+id, map[string]any{"display_name": nil}), 400, "validation_failed")
	})

	t.Run("departemen dan kantor", func(t *testing.T) {
		r := viewer.do("GET", "/api/v1/workspaces/"+demoWS+"/departments", nil)
		expect(t, r, 200, "")
		deps := r.list("departments")
		if len(deps) != 4 {
			t.Fatalf("divisi: %s", r.raw)
		}
		depID := deps[1].(map[string]any)["id"].(string)
		expect(t, member.do("PUT", "/api/v1/departments/"+depID, map[string]string{"name": "Tim Teknik"}), 403, "forbidden")
		r = admin.do("PUT", "/api/v1/departments/"+depID, map[string]string{"name": "Tim Teknik"})
		expect(t, r, 200, "")
		expect(t, out.do("PUT", "/api/v1/departments/"+depID, map[string]string{"name": "x"}), 404, "department_not_found")

		seq := func() float64 {
			return admin.do("GET", "/api/v1/office/snapshot?workspace_id="+demoWS, nil).body["last_sequence"].(float64)
		}
		s0 := seq()
		r = admin.do("PUT", "/api/v1/office?workspace_id="+demoWS, map[string]string{"name": "Kantor Tes"})
		expect(t, r, 200, "")
		if seq() != s0+1 {
			t.Errorf("ganti nama kantor harus menaikkan last_sequence")
		}
		// Posisi wander: slot dikenal disimpan, anchored & tak dikenal diabaikan, sequence tetap.
		s1 := seq()
		r = member.do("PUT", "/api/v1/office/avatars?workspace_id="+demoWS, map[string]any{"avatars": []map[string]any{
			{"slot_id": "dummy:content:7", "x": 1.5, "z": -2, "level": 0, "facing": 0.5, "activity": "walking"},
			{"slot_id": "dummy:lobby:reception", "x": 9, "z": 9, "level": 0, "facing": 0, "activity": "walking"},
			{"slot_id": "agent:tidak-ada", "x": 0, "z": 0, "level": 0, "facing": 0, "activity": "idle"},
		}})
		expect(t, r, 200, "")
		if r.body["saved"] != float64(1) {
			t.Errorf("saved = %v, mau 1", r.body["saved"])
		}
		if seq() != s1 {
			t.Errorf("posisi wander tidak boleh menaikkan last_sequence")
		}
	})

	t.Run("internal: token, status agent, run task", func(t *testing.T) {
		expect(t, anon.do("PUT", "/internal/v1/agents/x/status", map[string]any{}), 401, "unauthenticated")
		agents := admin.do("GET", "/api/v1/workspaces/"+demoWS+"/agents", nil).list("agents")
		dev, qa := agentID(agents, "developer"), agentID(agents, "qa")
		otherAgent := createOtherAgent(t, out, otherWS)

		expect(t, internal.do("PUT", "/internal/v1/agents/"+dev+"/status", map[string]any{"status": "COMMUNICATING"}), 400, "validation_failed")
		expect(t, internal.do("PUT", "/internal/v1/agents/"+dev+"/status", map[string]any{"status": "WORKING", "peer_agent_id": qa}), 400, "validation_failed")
		expect(t, internal.do("PUT", "/internal/v1/agents/"+dev+"/status", map[string]any{"status": "COMMUNICATING", "peer_agent_id": otherAgent}), 400, "validation_failed")
		expect(t, internal.do("PUT", "/internal/v1/agents/"+dev+"/status", map[string]any{"status": "WALKING"}), 400, "validation_failed")
		r := internal.do("PUT", "/internal/v1/agents/"+dev+"/status", map[string]any{"status": "COMMUNICATING", "peer_agent_id": qa, "current_task_id": taskID})
		expect(t, r, 200, "")
		if r.obj("agent")["peer_agent_id"] != qa {
			t.Fatalf("peer: %s", r.raw)
		}
		// Semua AgentStatus kontrak diterima database (CHECK sama dengan contract.json).
		for _, st := range contract.AgentStatuses() {
			body := map[string]any{"status": st}
			if contract.AgentStatusNeedsPeer(st) {
				body["peer_agent_id"] = qa
			}
			expect(t, internal.do("PUT", "/internal/v1/agents/"+dev+"/status", body), 200, "")
		}

		// QUEUED → RUNNING membuka run; IN_REVIEW menutupnya SUCCEEDED; COMPLETED mengisi completed_at.
		expect(t, internal.do("POST", "/internal/v1/tasks/"+taskID+"/transition", map[string]any{"status": "COMPLETED"}), 409, "invalid_transition")
		expect(t, internal.do("POST", "/internal/v1/tasks/"+taskID+"/transition", map[string]any{"status": "RUNNING"}), 200, "")
		d := internal.do("GET", "/internal/v1/tasks/"+taskID, nil)
		runs := d.list("runs")
		if len(runs) != 1 || runs[0].(map[string]any)["status"] != "RUNNING" || runs[0].(map[string]any)["agent_id"] != dev {
			t.Fatalf("run harus dibuka untuk assignee: %s", d.raw)
		}
		expect(t, internal.do("POST", "/internal/v1/tasks/"+taskID+"/transition", map[string]any{"status": "BLOCKED"}), 200, "")
		expect(t, internal.do("POST", "/internal/v1/tasks/"+taskID+"/transition", map[string]any{"status": "RUNNING"}), 200, "")
		expect(t, internal.do("POST", "/internal/v1/tasks/"+taskID+"/transition", map[string]any{"status": "IN_REVIEW", "summary": "selesai v1"}), 200, "")
		runID := runs[0].(map[string]any)["id"].(string)
		// result hanya untuk COMPLETED; run_id harus run milik tugas ini.
		expect(t, internal.do("POST", "/internal/v1/tasks/"+taskID+"/transition", map[string]any{"status": "RUNNING", "result": "x"}), 400, "validation_failed")
		expect(t, internal.do("POST", "/internal/v1/tasks/"+taskID+"/transition", map[string]any{"status": "COMPLETED", "run_id": "00000000-0000-0000-0000-000000000000"}), 400, "validation_failed")
		r = internal.do("POST", "/internal/v1/tasks/"+taskID+"/transition", map[string]any{"status": "COMPLETED", "result": "hasil akhir", "run_id": runID})
		expect(t, r, 200, "")
		if r.obj("task")["completed_at"] == nil || r.obj("task")["result"] != "hasil akhir" {
			t.Fatalf("completed_at/result kosong: %s", r.raw)
		}
		d = member.do("GET", "/api/v1/tasks/"+taskID, nil)
		runs = d.list("runs")
		if len(runs) != 1 || runs[0].(map[string]any)["status"] != "SUCCEEDED" || runs[0].(map[string]any)["summary"] != "selesai v1" {
			t.Fatalf("BLOCKED → RUNNING melanjutkan run yang sama, IN_REVIEW menutupnya: %s", d.raw)
		}

		// Task tanpa penanggung jawab tidak bisa RUNNING, kecuali AI Engine menunjuk satu.
		r = member.do("POST", "/api/v1/tasks", map[string]any{"workspace_id": demoWS, "title": "tanpa assignee"})
		lone := r.obj("task")["id"].(string)
		member.do("POST", "/api/v1/tasks/"+lone+"/execute", nil)
		expect(t, internal.do("POST", "/internal/v1/tasks/"+lone+"/transition", map[string]any{"status": "RUNNING"}), 409, "invalid_transition")
		expect(t, internal.do("POST", "/internal/v1/tasks/"+lone+"/transition", map[string]any{"status": "RUNNING", "assignee_agent_id": otherAgent}), 400, "validation_failed")
		r = internal.do("POST", "/internal/v1/tasks/"+lone+"/transition", map[string]any{"status": "RUNNING", "assignee_agent_id": qa})
		expect(t, r, 200, "")
		if r.obj("task")["assignee_agent_id"] != qa {
			t.Fatalf("assignee harus diisi saat RUNNING: %s", r.raw)
		}

		// Daftar agent untuk AI Engine.
		r = internal.do("GET", "/internal/v1/workspaces/"+demoWS+"/agents", nil)
		expect(t, r, 200, "")
		if len(r.list("agents")) < 7 {
			t.Fatalf("agent internal: %s", r.raw)
		}
		expect(t, internal.do("GET", "/internal/v1/workspaces/00000000-0000-0000-0000-000000000000/agents", nil), 404, "workspace_not_found")
	})

	t.Run("event log berurutan", func(t *testing.T) {
		var n, maxSeq, last int64
		if err := e.pool.QueryRow(ctx, `SELECT count(*), coalesce(max(sequence), 0) FROM agent_events WHERE workspace_id = $1`, demoWS).Scan(&n, &maxSeq); err != nil {
			t.Fatal(err)
		}
		_ = e.pool.QueryRow(ctx, `SELECT last_sequence FROM workspaces WHERE id = $1`, demoWS).Scan(&last)
		if n == 0 || n != maxSeq || maxSeq != last {
			t.Errorf("event %d, sequence maksimal %d, last_sequence %d: harus sama dan tanpa celah", n, maxSeq, last)
		}
	})

	t.Run("error umum", func(t *testing.T) {
		expect(t, admin.do("GET", "/api/v1/tidak-ada", nil), 404, "not_found")
		expect(t, admin.do("DELETE", "/api/v1/workspaces", nil), 405, "method_not_allowed")
		expect(t, admin.do("GET", "/api/v1/office/snapshot", nil), 400, "workspace_required")
		req, _ := http.NewRequest("POST", srv.URL+"/api/v1/tasks", strings.NewReader("[1,2]"))
		req.Header.Set("Content-Type", "application/json")
		res, _ := admin.hc.Do(req)
		res.Body.Close()
		if res.StatusCode != 400 {
			t.Errorf("body array harus 400, dapat %d", res.StatusCode)
		}
		big := strings.Repeat("a", 2<<20)
		req, _ = http.NewRequest("POST", srv.URL+"/api/v1/tasks", strings.NewReader(`{"title":"`+big+`"}`))
		req.Header.Set("Content-Type", "application/json")
		res, _ = admin.hc.Do(req)
		res.Body.Close()
		if res.StatusCode != 413 {
			t.Errorf("body > 1 MB harus 413, dapat %d", res.StatusCode)
		}
	})
}

func agentID(agents []any, name string) string {
	for _, a := range agents {
		m := a.(map[string]any)
		if m["name"] == name {
			return m["id"].(string)
		}
	}
	return ""
}

func deskMap(agents []any) map[string]any {
	out := map[string]any{}
	for _, a := range agents {
		m := a.(map[string]any)
		out[m["name"].(string)] = m["desk_index"]
	}
	return out
}

func createOtherAgent(t *testing.T, c *client, ws string) string {
	t.Helper()
	r := c.do("POST", "/api/v1/agents", map[string]any{"workspace_id": ws, "name": "luar", "role": "qa", "division": "tech"})
	expect(t, r, 201, "")
	return r.obj("agent")["id"].(string)
}

// Pastikan paket office tetap terpakai bila fixture berubah bentuk.
var _ = office.AssignAll
