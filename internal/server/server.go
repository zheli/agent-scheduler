package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zzz/agent-scheduler/internal/cron"
	"github.com/zzz/agent-scheduler/internal/model"
	"github.com/zzz/agent-scheduler/internal/runner"
	"github.com/zzz/agent-scheduler/internal/scheduler"
	"github.com/zzz/agent-scheduler/internal/store"
	"github.com/zzz/agent-scheduler/web"
)

const maxJSONBodyBytes = 1 << 20 // 1 MiB

var validThinkingLevels = map[string]bool{
	"":        true,
	"off":     true,
	"minimal": true,
	"low":     true,
	"medium":  true,
	"high":    true,
	"xhigh":   true,
	"max":     true,
}

// Server serves the HTTP REST/SSE API and embedded Web UI.
type Server struct {
	store     *store.Store
	runner    *runner.Runner
	scheduler *scheduler.Scheduler
	mux       *http.ServeMux

	mu             sync.Mutex
	piVersion      string
	piVersionRead  bool
	cachedModels   []model.PiModel
	modelsCachedAt time.Time
}

// New constructs a Server with all API routes and static web assets registered.
func New(st *store.Store, r *runner.Runner, sched *scheduler.Scheduler) *Server {
	s := &Server{
		store:     st,
		runner:    r,
		scheduler: sched,
		mux:       http.NewServeMux(),
	}
	s.registerRoutes()
	return s
}

// Handler returns the root http.Handler.
func (s *Server) Handler() http.Handler {
	return s.mux
}

func (s *Server) registerRoutes() {
	// Status & Pi helpers
	s.mux.HandleFunc("GET /api/status", s.handleStatus)
	s.mux.HandleFunc("GET /api/pi/models", s.handlePiModels)
	s.mux.HandleFunc("POST /api/cron/preview", s.handleCronPreview)

	// Jobs CRUD & actions
	s.mux.HandleFunc("GET /api/jobs", s.handleListJobs)
	s.mux.HandleFunc("POST /api/jobs", s.handleCreateJob)
	s.mux.HandleFunc("GET /api/jobs/{id}", s.handleGetJob)
	s.mux.HandleFunc("PUT /api/jobs/{id}", s.handleUpdateJob)
	s.mux.HandleFunc("DELETE /api/jobs/{id}", s.handleDeleteJob)
	s.mux.HandleFunc("POST /api/jobs/{id}/toggle", s.handleToggleJob)
	s.mux.HandleFunc("POST /api/jobs/{id}/run", s.handleTriggerJob)

	// Runs & live SSE stream
	s.mux.HandleFunc("GET /api/runs", s.handleListRuns)
	s.mux.HandleFunc("GET /api/runs/{id}", s.handleGetRun)
	s.mux.HandleFunc("DELETE /api/runs/{id}", s.handleDeleteRun)
	s.mux.HandleFunc("POST /api/runs/{id}/cancel", s.handleCancelRun)
	s.mux.HandleFunc("GET /api/runs/{id}/events", s.handleRunEvents)
	s.mux.HandleFunc("GET /api/runs/{id}/stream", s.handleRunStream)

	// Embedded Web UI
	s.mux.HandleFunc("GET /", s.handleUI)
}

func (s *Server) handleUI(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/")
	if path == "" {
		path = "index.html"
	}

	data, err := fs.ReadFile(web.Assets, path)
	if err != nil {
		// SPA fallback only for non-file, non-API paths
		if !strings.HasPrefix(r.URL.Path, "/api/") && !strings.Contains(path, ".") {
			data, err = fs.ReadFile(web.Assets, "index.html")
			path = "index.html"
		}
		if err != nil {
			http.NotFound(w, r)
			return
		}
	}

	switch {
	case strings.HasSuffix(path, ".html"):
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
	case strings.HasSuffix(path, ".css"):
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
	case strings.HasSuffix(path, ".js"):
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
	}
	_, _ = w.Write(data)
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	jobs := s.store.ListJobs()
	enabled := 0
	for _, j := range jobs {
		if j.Enabled {
			enabled++
		}
	}
	runs := s.store.ListRuns("", 0)
	now := time.Now()
	tzName, _ := now.Zone()

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"now":              now.UTC(),
		"localTime":        now.Format(time.RFC3339),
		"timezone":         tzName,
		"dataDir":          s.store.DataDir(),
		"piBin":            s.runner.PiBin(),
		"piVersion":        s.getPiVersion(r.Context()),
		"jobsCount":        len(jobs),
		"enabledJobsCount": enabled,
		"activeRunsCount":  s.runner.ActiveCount(),
		"totalRunsCount":   len(runs),
	})
}

func (s *Server) getPiVersion(ctx context.Context) string {
	s.mu.Lock()
	if s.piVersionRead {
		v := s.piVersion
		s.mu.Unlock()
		return v
	}
	s.mu.Unlock()

	vCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	v, err := runner.PiVersion(vCtx, s.runner.PiBin())
	if err != nil {
		return ""
	}

	s.mu.Lock()
	s.piVersion = v
	s.piVersionRead = true
	s.mu.Unlock()
	return v
}

func (s *Server) handlePiModels(w http.ResponseWriter, r *http.Request) {
	refresh := r.URL.Query().Get("refresh") == "1" || r.URL.Query().Get("refresh") == "true"

	s.mu.Lock()
	if !refresh && len(s.cachedModels) > 0 && time.Since(s.modelsCachedAt) < 5*time.Minute {
		models := append([]model.PiModel(nil), s.cachedModels...)
		cachedAt := s.modelsCachedAt
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"models":   models,
			"cachedAt": cachedAt,
		})
		return
	}
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	models, err := runner.ListModels(ctx, s.runner.PiBin())
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Sprintf("failed to list pi models: %v", err))
		return
	}

	now := time.Now().UTC()
	s.mu.Lock()
	s.cachedModels = append([]model.PiModel(nil), models...)
	s.modelsCachedAt = now
	s.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"models":   models,
		"cachedAt": now,
	})
}

func (s *Server) handleCronPreview(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Schedule string `json:"schedule"`
		Timezone string `json:"timezone"`
		Count    int    `json:"count"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Count <= 0 || req.Count > 20 {
		req.Count = 5
	}

	sched, err := cron.Parse(req.Schedule)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"valid": false,
			"error": err.Error(),
		})
		return
	}
	loc, err := cron.LoadLocation(req.Timezone)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"valid": false,
			"error": err.Error(),
		})
		return
	}

	next := sched.NextN(time.Now(), loc, req.Count)
	formatted := make([]string, 0, len(next))
	for _, t := range next {
		formatted = append(formatted, t.Format(time.RFC3339))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"valid":    true,
		"timezone": loc.String(),
		"nextRuns": formatted,
	})
}

func (s *Server) handleListJobs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"jobs": s.scheduler.JobSummaries(),
	})
}

func (s *Server) handleGetJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	summary, err := s.scheduler.JobSummary(id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "job not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

func (s *Server) handleCreateJob(w http.ResponseWriter, r *http.Request) {
	var job model.Job
	if err := decodeJSON(w, r, &job); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := normalizeAndValidateJob(&job); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	created, err := s.store.CreateJob(&job)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	s.scheduler.Reload()

	summary, _ := s.scheduler.JobSummary(created.ID)
	writeJSON(w, http.StatusCreated, summary)
}

func (s *Server) handleUpdateJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var job model.Job
	if err := decodeJSON(w, r, &job); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := normalizeAndValidateJob(&job); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	updated, err := s.store.UpdateJob(id, &job)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "job not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.scheduler.Reload()

	summary, _ := s.scheduler.JobSummary(updated.ID)
	writeJSON(w, http.StatusOK, summary)
}

func (s *Server) handleDeleteJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.store.DeleteJob(id); errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "job not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.scheduler.Reload()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleToggleJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	job, err := s.store.GetJob(id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "job not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if r.Body != nil {
		err := decodeJSONAllowEmpty(w, r, &body)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if body.Enabled != nil {
		job.Enabled = *body.Enabled
	} else {
		job.Enabled = !job.Enabled
	}

	if _, err := s.store.UpdateJob(id, job); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.scheduler.Reload()

	summary, _ := s.scheduler.JobSummary(id)
	writeJSON(w, http.StatusOK, summary)
}

func (s *Server) handleTriggerJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	force := r.URL.Query().Get("force") == "1" || r.URL.Query().Get("force") == "true"

	run, err := s.scheduler.TriggerNow(id, force)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "job not found")
		return
	}
	if errors.Is(err, runner.ErrAlreadyRunning) {
		writeError(w, http.StatusConflict, "job already has an active run (pass ?force=1 to override)")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, run)
}

func (s *Server) handleListRuns(w http.ResponseWriter, r *http.Request) {
	jobID := strings.TrimSpace(r.URL.Query().Get("jobId"))
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			if n > 1000 {
				n = 1000
			}
			limit = n
		}
	}
	runs := s.store.ListRuns(jobID, limit)
	writeJSON(w, http.StatusOK, map[string]any{
		"runs": runs,
	})
}

func (s *Server) handleGetRun(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	run, err := s.store.GetRun(id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "run not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, run)
}

func (s *Server) handleDeleteRun(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := s.store.DeleteRun(id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "run not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleCancelRun(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.store.GetRun(id); errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "run not found")
		return
	}
	if err := s.runner.Cancel(id); errors.Is(err, runner.ErrNotRunning) {
		writeError(w, http.StatusConflict, "run is not currently active")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"ok":    true,
		"runId": id,
	})
}

func (s *Server) handleRunEvents(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.store.GetRun(id); errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "run not found")
		return
	}
	lines, err := s.runner.ReadEvents(id)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	events := make([]json.RawMessage, 0, len(lines))
	for _, line := range lines {
		if json.Valid(line) {
			events = append(events, json.RawMessage(line))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"events": events,
	})
}

func (s *Server) handleRunStream(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	run, err := s.store.GetRun(id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "run not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	// Clear any server write deadline for long-lived SSE streams.
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	history, ch, unsubscribe, active, err := s.runner.Subscribe(id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer unsubscribe()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	sendEvent := func(eventName string, data []byte) error {
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventName, data); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}

	if runBytes, err := json.Marshal(run); err == nil {
		if err := sendEvent("run", runBytes); err != nil {
			return
		}
	}

	for _, line := range history {
		if err := sendEvent("pi", line); err != nil {
			return
		}
	}

	if !active {
		if latest, err := s.store.GetRun(id); err == nil {
			if b, err := json.Marshal(latest); err == nil {
				_ = sendEvent("done", b)
			}
		}
		return
	}

	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case line, ok := <-ch:
			if !ok {
				if latest, err := s.store.GetRun(id); err == nil {
					if b, err := json.Marshal(latest); err == nil {
						_ = sendEvent("done", b)
					}
				}
				return
			}
			if err := sendEvent("pi", line); err != nil {
				return
			}
		case <-keepalive.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func normalizeAndValidateJob(job *model.Job) error {
	job.Name = strings.TrimSpace(job.Name)
	job.Description = strings.TrimSpace(job.Description)
	job.Schedule = strings.TrimSpace(job.Schedule)
	job.Timezone = strings.TrimSpace(job.Timezone)
	job.Cwd = strings.TrimSpace(job.Cwd)
	job.Prompt = strings.TrimSpace(job.Prompt)
	job.Model = strings.TrimSpace(job.Model)
	job.Thinking = strings.TrimSpace(strings.ToLower(job.Thinking))
	job.AppendSystemPrompt = strings.TrimSpace(job.AppendSystemPrompt)
	job.Tools = strings.TrimSpace(job.Tools)
	job.ExcludeTools = strings.TrimSpace(job.ExcludeTools)
	job.ConcurrencyPolicy = strings.TrimSpace(strings.ToLower(job.ConcurrencyPolicy))

	if job.Name == "" {
		return fmt.Errorf("name is required")
	}
	if len(job.Name) > 120 {
		return fmt.Errorf("name must be 120 characters or fewer")
	}
	if job.Schedule == "" {
		return fmt.Errorf("schedule is required")
	}
	if _, err := cron.Parse(job.Schedule); err != nil {
		return fmt.Errorf("invalid schedule: %w", err)
	}
	if job.Timezone == "" {
		job.Timezone = "Local"
	}
	if _, err := cron.LoadLocation(job.Timezone); err != nil {
		return err
	}
	if job.Cwd == "" {
		return fmt.Errorf("working directory (cwd) is required")
	}
	expandedCwd := runner.ExpandPath(job.Cwd)
	info, err := os.Stat(expandedCwd)
	if err != nil {
		return fmt.Errorf("working directory %q does not exist: %w", job.Cwd, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("working directory %q is not a directory", job.Cwd)
	}
	if job.Prompt == "" {
		return fmt.Errorf("prompt is required")
	}
	if !validThinkingLevels[job.Thinking] {
		return fmt.Errorf("invalid thinking level %q", job.Thinking)
	}
	if job.ConcurrencyPolicy == "" {
		job.ConcurrencyPolicy = "forbid"
	}
	if job.ConcurrencyPolicy != "forbid" && job.ConcurrencyPolicy != "allow" {
		return fmt.Errorf("concurrencyPolicy must be \"forbid\" or \"allow\"")
	}
	if job.TimeoutSeconds <= 0 {
		job.TimeoutSeconds = 1800
	}
	if job.TimeoutSeconds > 86400 {
		return fmt.Errorf("timeoutSeconds must be <= 86400 (24h)")
	}

	// Clean skills and extraArgs slices
	var cleanSkills []string
	for _, s := range job.Skills {
		if t := strings.TrimSpace(s); t != "" {
			cleanSkills = append(cleanSkills, t)
		}
	}
	job.Skills = cleanSkills

	var cleanArgs []string
	for _, a := range job.ExtraArgs {
		if t := strings.TrimSpace(a); t != "" {
			cleanArgs = append(cleanArgs, t)
		}
	}
	job.ExtraArgs = cleanArgs

	if len(job.Env) > 0 {
		cleanEnv := make(map[string]string, len(job.Env))
		for k, v := range job.Env {
			k = strings.TrimSpace(k)
			if k != "" {
				cleanEnv[k] = v
			}
		}
		job.Env = cleanEnv
	}
	return nil
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func decodeJSONAllowEmpty(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return fmt.Errorf("read body: %w", err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{
		"error": msg,
	})
}
