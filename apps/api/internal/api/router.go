package api

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/hikmal27/ai-3d-office/apps/api/internal/config"
	"github.com/hikmal27/ai-3d-office/apps/api/internal/service"
)

type handlers struct {
	svc     *service.Service
	cfg     config.Config
	log     *slog.Logger
	limiter *loginLimiter
}

// NewRouter merakit semua rute /api/v1 dan /internal/v1.
func NewRouter(svc *service.Service, cfg config.Config, log *slog.Logger) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.HandleMethodNotAllowed = true
	r.ContextWithFallback = true
	// Next.js (rewrite /api/v1) berjalan di mesin yang sama; X-Forwarded-For darinya dipercaya
	// untuk ClientIP (rate limit login, audit sesi). Proxy lain tidak.
	_ = r.SetTrustedProxies([]string{"127.0.0.1", "::1"})

	h := &handlers{svc: svc, cfg: cfg, log: log, limiter: newLoginLimiter(10, 10*time.Minute)}
	r.Use(recovery(log), requestLog(log), noStore())
	r.NoRoute(func(c *gin.Context) {
		fail(c, http.StatusNotFound, "not_found", fmt.Sprintf("%s tidak ada", c.Request.URL.Path))
	})
	r.NoMethod(func(c *gin.Context) {
		fail(c, http.StatusMethodNotAllowed, "method_not_allowed", fmt.Sprintf("%s tidak didukung di %s", c.Request.Method, c.Request.URL.Path))
	})

	v1 := r.Group("/api/v1", requireJSON())
	v1.GET("/health", h.health)
	v1.POST("/auth/login", h.login)
	v1.POST("/auth/logout", h.logout)

	authed := v1.Group("", h.requireSession)
	authed.GET("/auth/me", h.me)
	authed.GET("/workspaces", h.listWorkspaces)
	authed.GET("/workspaces/:id/agents", h.listAgents)
	authed.GET("/workspaces/:id/tasks", h.listTasks)
	authed.GET("/workspaces/:id/departments", h.listDepartments)
	authed.PUT("/departments/:id", h.updateDepartment)
	authed.POST("/agents", h.createAgent)
	authed.PUT("/agents/:id", h.updateAgent)
	authed.POST("/tasks", h.createTask)
	authed.GET("/tasks/:id", h.getTask)
	authed.POST("/tasks/:id/execute", h.executeTask)
	authed.POST("/tasks/:id/approve", h.approveTask)
	authed.POST("/tasks/:id/cancel", h.cancelTask)
	authed.POST("/tasks/:id/retry", h.retryTask)
	authed.POST("/approval-requests/:id/decide", h.decideApproval)
	authed.GET("/artifacts/:id", h.getArtifact)
	authed.GET("/workspaces/:id/events", h.listEvents)
	authed.GET("/office", h.getOffice)
	authed.PUT("/office", h.updateOffice)
	authed.PUT("/office/avatars", h.saveAvatars)
	authed.GET("/office/snapshot", h.snapshot)

	// Rute internal hanya ada bila token layanan diset; tanpa token rutenya 404.
	if cfg.InternalToken != "" {
		in := r.Group("/internal/v1", requireInternalToken(cfg.InternalToken), requireJSON())
		in.GET("/workspaces/:id/agents", h.internalListAgents)
		in.GET("/tasks/:id", h.internalGetTask)
		in.POST("/tasks/:id/transition", h.internalTransition)
		in.PUT("/agents/:id/status", h.internalAgentStatus)
		in.POST("/agents/:id/messages", h.internalAgentMessage)
		in.POST("/tasks/:id/claim", h.internalClaim)
		in.POST("/tasks/:id/heartbeat", h.internalHeartbeat)
		in.POST("/tasks/:id/release", h.internalRelease)
		in.POST("/tasks/:id/progress", h.internalProgress)
		in.POST("/tasks/:id/approval-requests", h.internalRequestApproval)
		in.POST("/tasks/:id/artifacts", h.internalArtifact)
	}
	return r
}

// ------------------------------------------------------------------ umum --

func (h *handlers) health(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()
	db := "ok"
	if err := h.svc.Pool().Ping(ctx); err != nil {
		db = "error"
	}
	queue := h.svc.QueueStatus(ctx)
	status, code := "ok", http.StatusOK
	if db != "ok" {
		status, code = "down", http.StatusServiceUnavailable
	} else if queue == "error" {
		status = "degraded"
	}
	c.JSON(code, gin.H{"status": status, "database": db, "queue": queue})
}

func (h *handlers) login(c *gin.Context) {
	var in struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !bindJSON(c, &in) {
		return
	}
	key := c.ClientIP()
	if ok, wait := h.limiter.allow(key, time.Now()); !ok {
		c.Header("Retry-After", fmt.Sprint(int(math.Ceil(wait.Seconds()))))
		fail(c, http.StatusTooManyRequests, "too_many_requests", "terlalu banyak percobaan masuk, coba lagi nanti")
		return
	}
	u, token, err := h.svc.Login(c.Request.Context(), in.Email, in.Password, service.SessionMeta{
		UserAgent: c.Request.UserAgent(), IP: c.ClientIP(),
	})
	if err != nil {
		writeErr(c, h.log, err)
		return
	}
	h.setSessionCookie(c, token, int(h.cfg.SessionTTL.Seconds()))
	c.JSON(http.StatusOK, gin.H{"user": u})
}

func (h *handlers) logout(c *gin.Context) {
	if err := h.svc.Logout(c.Request.Context(), sessionToken(c)); err != nil {
		writeErr(c, h.log, err)
		return
	}
	h.setSessionCookie(c, "", -1)
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (h *handlers) me(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"user": c.MustGet(ctxUser)})
}

// respond menulis hasil atau error dengan satu baris di setiap handler.
func respond[T any](h *handlers, c *gin.Context, status int, wrap func(T) any, v T, err error) {
	if err != nil {
		writeErr(c, h.log, err)
		return
	}
	c.JSON(status, wrap(v))
}

func raw[T any](v T) any { return v }

// ------------------------------------------------------------- workspace --

func (h *handlers) listWorkspaces(c *gin.Context) {
	v, err := h.svc.ListWorkspaces(c, actor(c))
	respond(h, c, http.StatusOK, func(v []service.Workspace) any { return gin.H{"workspaces": v} }, v, err)
}

func (h *handlers) listDepartments(c *gin.Context) {
	v, err := h.svc.ListDepartments(c, actor(c), c.Param("id"))
	respond(h, c, http.StatusOK, func(v []service.Department) any { return gin.H{"departments": v} }, v, err)
}

func (h *handlers) updateDepartment(c *gin.Context) {
	var in struct {
		Name string `json:"name"`
	}
	if !bindJSON(c, &in) {
		return
	}
	v, err := h.svc.UpdateDepartment(c, actor(c), c.Param("id"), in.Name)
	respond(h, c, http.StatusOK, func(v service.Department) any { return gin.H{"department": v} }, v, err)
}

// ----------------------------------------------------------------- agent --

func (h *handlers) listAgents(c *gin.Context) {
	v, err := h.svc.ListAgents(c, actor(c), c.Param("id"))
	respond(h, c, http.StatusOK, func(v []service.Agent) any { return gin.H{"agents": v} }, v, err)
}

func (h *handlers) createAgent(c *gin.Context) {
	var in service.CreateAgentInput
	if !bindJSON(c, &in) {
		return
	}
	v, err := h.svc.CreateAgent(c, actor(c), in)
	respond(h, c, http.StatusCreated, func(v service.Agent) any { return gin.H{"agent": v} }, v, err)
}

func (h *handlers) updateAgent(c *gin.Context) {
	var in service.UpdateAgentInput
	if !bindJSON(c, &in) {
		return
	}
	v, err := h.svc.UpdateAgent(c, actor(c), c.Param("id"), in)
	respond(h, c, http.StatusOK, func(v service.Agent) any { return gin.H{"agent": v} }, v, err)
}

// ------------------------------------------------------------------ task --

func (h *handlers) listTasks(c *gin.Context) {
	v, err := h.svc.ListTasks(c, actor(c), c.Param("id"))
	respond(h, c, http.StatusOK, func(v []service.Task) any { return gin.H{"tasks": v} }, v, err)
}

func (h *handlers) createTask(c *gin.Context) {
	var in service.CreateTaskInput
	if !bindJSON(c, &in) {
		return
	}
	v, err := h.svc.CreateTask(c, actor(c), in)
	respond(h, c, http.StatusCreated, func(v service.Task) any { return gin.H{"task": v} }, v, err)
}

func (h *handlers) getTask(c *gin.Context) {
	v, err := h.svc.GetTask(c, actor(c), c.Param("id"))
	respond(h, c, http.StatusOK, raw[service.TaskDetail], v, err)
}

func taskResult(v service.Task) any { return gin.H{"task": v} }

func (h *handlers) executeTask(c *gin.Context) {
	v, err := h.svc.ExecuteTask(c, actor(c), c.Param("id"))
	respond(h, c, http.StatusOK, taskResult, v, err)
}

func (h *handlers) approveTask(c *gin.Context) {
	v, err := h.svc.ApproveTask(c, actor(c), c.Param("id"))
	respond(h, c, http.StatusOK, taskResult, v, err)
}

func (h *handlers) cancelTask(c *gin.Context) {
	var in struct {
		Reason string `json:"reason"`
	}
	if !bindJSON(c, &in) {
		return
	}
	v, err := h.svc.CancelTask(c, actor(c), c.Param("id"), in.Reason)
	respond(h, c, http.StatusOK, taskResult, v, err)
}

// ---------------------------------------------------------------- kantor --

func (h *handlers) getOffice(c *gin.Context) {
	v, err := h.svc.GetOffice(c, actor(c), c.Query("workspace_id"))
	respond(h, c, http.StatusOK, raw[service.Office], v, err)
}

func (h *handlers) updateOffice(c *gin.Context) {
	var in struct {
		Name string `json:"name"`
	}
	if !bindJSON(c, &in) {
		return
	}
	v, err := h.svc.UpdateOffice(c, actor(c), c.Query("workspace_id"), in.Name)
	respond(h, c, http.StatusOK, raw[service.Office], v, err)
}

func (h *handlers) saveAvatars(c *gin.Context) {
	var in struct {
		Avatars []service.AvatarPosition `json:"avatars"`
	}
	if !bindJSON(c, &in) {
		return
	}
	n, err := h.svc.SaveAvatarPositions(c, actor(c), c.Query("workspace_id"), in.Avatars)
	respond(h, c, http.StatusOK, func(n int) any { return gin.H{"saved": n} }, n, err)
}

func (h *handlers) snapshot(c *gin.Context) {
	v, err := h.svc.Snapshot(c, actor(c), c.Query("workspace_id"))
	respond(h, c, http.StatusOK, raw[service.Snapshot], v, err)
}

// -------------------------------------------------------------- internal --

func (h *handlers) internalListAgents(c *gin.Context) {
	v, err := h.svc.ListAgentsInternal(c, c.Param("id"))
	respond(h, c, http.StatusOK, func(v []service.Agent) any { return gin.H{"agents": v} }, v, err)
}

func (h *handlers) internalGetTask(c *gin.Context) {
	v, err := h.svc.GetTaskInternal(c, c.Param("id"))
	respond(h, c, http.StatusOK, raw[service.TaskDetail], v, err)
}

func (h *handlers) internalTransition(c *gin.Context) {
	var in service.TransitionInput
	if !bindJSON(c, &in) {
		return
	}
	v, err := h.svc.TransitionTask(c, c.Param("id"), in)
	respond(h, c, http.StatusOK, taskResult, v, err)
}

func (h *handlers) internalAgentStatus(c *gin.Context) {
	var in service.AgentStatusInput
	if !bindJSON(c, &in) {
		return
	}
	v, err := h.svc.SetAgentStatus(c, c.Param("id"), in)
	respond(h, c, http.StatusOK, func(v service.Agent) any { return gin.H{"agent": v} }, v, err)
}

// ---------------------------------------------------------------- Phase 4 --

func (h *handlers) retryTask(c *gin.Context) {
	if !bindJSON(c, &struct{}{}) {
		return
	}
	v, err := h.svc.RetryTask(c, actor(c), c.Param("id"))
	respond(h, c, http.StatusCreated, taskResult, v, err)
}

func (h *handlers) decideApproval(c *gin.Context) {
	var in service.DecideApprovalInput
	if !bindJSON(c, &in) {
		return
	}
	v, err := h.svc.DecideApproval(c, actor(c), c.Param("id"), in)
	respond(h, c, http.StatusOK, func(v service.ApprovalRequest) any { return gin.H{"approval_request": v} }, v, err)
}

func (h *handlers) getArtifact(c *gin.Context) {
	v, err := h.svc.GetArtifact(c, actor(c), c.Param("id"))
	respond(h, c, http.StatusOK, func(v service.Artifact) any { return gin.H{"artifact": v} }, v, err)
}

func (h *handlers) listEvents(c *gin.Context) {
	q := service.EventQuery{TaskID: c.Query("task_id"), Type: c.Query("type")}
	if v := c.Query("after"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			fail(c, http.StatusBadRequest, "validation_failed", "after harus bilangan bulat >= 0")
			return
		}
		q.After = n
	}
	if v := c.Query("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 500 {
			fail(c, http.StatusBadRequest, "validation_failed", "limit harus 1–500")
			return
		}
		q.Limit = n
	}
	events, last, err := h.svc.ListEvents(c, actor(c), c.Param("id"), q)
	if err != nil {
		writeErr(c, h.log, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"events": events, "last_sequence": last})
}

func (h *handlers) internalAgentMessage(c *gin.Context) {
	var in service.AgentMessageInput
	if !bindJSON(c, &in) {
		return
	}
	v, err := h.svc.PostAgentMessage(c, c.Param("id"), in)
	respond(h, c, http.StatusCreated, func(v service.Message) any { return gin.H{"message": v} }, v, err)
}

func (h *handlers) internalClaim(c *gin.Context) {
	var in service.ClaimInput
	if !bindJSON(c, &in) {
		return
	}
	v, err := h.svc.ClaimTask(c, c.Param("id"), in)
	respond(h, c, http.StatusOK, raw[service.ClaimResult], v, err)
}

func (h *handlers) internalHeartbeat(c *gin.Context) {
	var in service.HeartbeatInput
	if !bindJSON(c, &in) {
		return
	}
	v, err := h.svc.HeartbeatTask(c, c.Param("id"), in)
	respond(h, c, http.StatusOK, raw[service.HeartbeatResult], v, err)
}

func (h *handlers) internalRelease(c *gin.Context) {
	var in struct {
		WorkerID string `json:"worker_id"`
	}
	if !bindJSON(c, &in) {
		return
	}
	if err := h.svc.ReleaseTask(c, c.Param("id"), in.WorkerID); err != nil {
		writeErr(c, h.log, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"released": true})
}

func (h *handlers) internalProgress(c *gin.Context) {
	var in service.ProgressInput
	if !bindJSON(c, &in) {
		return
	}
	v, err := h.svc.ReportProgress(c, c.Param("id"), in)
	respond(h, c, http.StatusOK, taskResult, v, err)
}

func (h *handlers) internalRequestApproval(c *gin.Context) {
	var in service.RequestApprovalInput
	if !bindJSON(c, &in) {
		return
	}
	v, err := h.svc.RequestApproval(c, c.Param("id"), in)
	respond(h, c, http.StatusOK, func(v []service.ApprovalRequest) any { return gin.H{"approval_requests": v} }, v, err)
}

func (h *handlers) internalArtifact(c *gin.Context) {
	var in service.ArtifactInput
	if !bindJSON(c, &in) {
		return
	}
	v, err := h.svc.SaveArtifact(c, c.Param("id"), in)
	respond(h, c, http.StatusOK, func(v service.Artifact) any { return gin.H{"artifact": v} }, v, err)
}
