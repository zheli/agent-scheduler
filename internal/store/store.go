package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zzz/agent-scheduler/internal/model"
)

var (
	ErrNotFound = errors.New("not found")
)

// Store persists jobs and run metadata/events on disk using atomic writes.
type Store struct {
	mu      sync.RWMutex
	dir     string
	runsDir string
	jobs    map[string]*model.Job
	runs    map[string]*model.Run
}

// Open initializes a Store rooted at dir and loads existing jobs and runs.
// Any runs left in "running" state from a previous crash are reconciled to "interrupted".
func Open(dir string) (*Store, error) {
	runsDir := filepath.Join(dir, "runs")
	if err := os.MkdirAll(runsDir, 0o755); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}

	s := &Store{
		dir:     dir,
		runsDir: runsDir,
		jobs:    make(map[string]*model.Job),
		runs:    make(map[string]*model.Run),
	}

	if err := s.loadJobs(); err != nil {
		return nil, err
	}
	if err := s.loadRuns(); err != nil {
		return nil, err
	}
	return s, nil
}

// DataDir returns the root directory of the store.
func (s *Store) DataDir() string {
	return s.dir
}

// JobsFileExists reports whether jobs.json already exists on disk.
func (s *Store) JobsFileExists() bool {
	_, err := os.Stat(filepath.Join(s.dir, "jobs.json"))
	return err == nil
}

// SeedDefaultJobs creates a disabled starter reflection job if jobs.json does not exist yet.
func (s *Store) SeedDefaultJobs() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.jobs) > 0 || s.JobsFileExists() {
		return nil
	}

	home, _ := os.UserHomeDir()
	defaultCwd := home
	if defaultCwd == "" {
		defaultCwd = "."
	}

	now := time.Now().UTC()
	example := &model.Job{
		ID:          "daily-agent-reflection",
		Name:        "Daily Agent Reflection & Skill Improvement",
		Description: "Example disabled job: reviews recent Pi agent conversations from the last 24h and proposes concrete skill, prompt, or workflow improvements.",
		Enabled:     false,
		Schedule:    "30 3 * * *",
		Timezone:    "Local",
		Cwd:         defaultCwd,
		Thinking:    "high",
		Prompt: strings.TrimSpace(`Review my recent AI coding agent conversations from the last 24 hours (for example under ~/.pi/agent/sessions/).

Goals:
1. Identify recurring friction points, mistakes, user corrections, wasted tool loops, or missing domain knowledge.
2. Separate genuinely reusable patterns from one-off quirks.
3. Produce a concise daily reflection report in Markdown with:
   - Summary of sessions inspected
   - Top 1-3 concrete improvements to skills, AGENTS.md rules, or helper scripts (with exact file paths and proposed diffs)
   - Items deferred until seen again

Do NOT push to git or modify files outside a dedicated report unless I explicitly update this prompt to enable edits.`),
		TimeoutSeconds:    1800,
		ConcurrencyPolicy: "forbid",
		CreatedAt:         now,
		UpdatedAt:         now,
	}

	s.jobs[example.ID] = example
	return s.saveJobsLocked()
}

func (s *Store) loadJobs() error {
	path := filepath.Join(s.dir, "jobs.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read jobs.json: %w", err)
	}
	var list []*model.Job
	if err := json.Unmarshal(data, &list); err != nil {
		return fmt.Errorf("parse jobs.json: %w", err)
	}
	for _, j := range list {
		if j != nil && j.ID != "" {
			s.jobs[j.ID] = j
		}
	}
	return nil
}

func (s *Store) saveJobsLocked() error {
	list := make([]*model.Job, 0, len(s.jobs))
	for _, j := range s.jobs {
		list = append(list, cloneJob(j))
	}
	sort.Slice(list, func(i, k int) bool {
		if list[i].CreatedAt.Equal(list[k].CreatedAt) {
			return list[i].ID < list[k].ID
		}
		return list[i].CreatedAt.Before(list[k].CreatedAt)
	})
	return writeJSONAtomic(filepath.Join(s.dir, "jobs.json"), list)
}

func (s *Store) loadRuns() error {
	entries, err := os.ReadDir(s.runsDir)
	if err != nil {
		return fmt.Errorf("read runs dir: %w", err)
	}
	now := time.Now().UTC()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		full := filepath.Join(s.runsDir, e.Name())
		data, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		var run model.Run
		if err := json.Unmarshal(data, &run); err != nil || run.ID == "" {
			continue
		}
		if run.Status == model.RunStatusRunning {
			run.Status = model.RunStatusInterrupted
			run.FinishedAt = &now
			run.DurationMs = now.Sub(run.StartedAt).Milliseconds()
			if run.ErrorMessage == "" {
				run.ErrorMessage = "daemon restarted while run was in progress"
			}
			_ = writeJSONAtomic(full, &run)
		}
		r := run
		s.runs[r.ID] = &r
	}
	return nil
}

// ListJobs returns all jobs sorted by creation time.
func (s *Store) ListJobs() []*model.Job {
	s.mu.RLock()
	defer s.mu.RUnlock()

	out := make([]*model.Job, 0, len(s.jobs))
	for _, j := range s.jobs {
		out = append(out, cloneJob(j))
	}
	sort.Slice(out, func(i, k int) bool {
		if out[i].CreatedAt.Equal(out[k].CreatedAt) {
			return out[i].ID < out[k].ID
		}
		return out[i].CreatedAt.Before(out[k].CreatedAt)
	})
	return out
}

// GetJob returns a single job by ID.
func (s *Store) GetJob(id string) (*model.Job, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	j, ok := s.jobs[id]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneJob(j), nil
}

// CreateJob assigns an ID if empty, stores the job, and persists jobs.json.
func (s *Store) CreateJob(j *model.Job) (*model.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().UTC()
	cp := cloneJob(j)
	if cp.ID == "" {
		cp.ID = generateJobID(cp.Name, s.jobs)
	} else if _, exists := s.jobs[cp.ID]; exists {
		return nil, fmt.Errorf("job id %q already exists", cp.ID)
	}
	cp.CreatedAt = now
	cp.UpdatedAt = now
	if cp.ConcurrencyPolicy == "" {
		cp.ConcurrencyPolicy = "forbid"
	}
	if cp.TimeoutSeconds <= 0 {
		cp.TimeoutSeconds = 1800
	}
	if cp.Timezone == "" {
		cp.Timezone = "Local"
	}

	s.jobs[cp.ID] = cp
	if err := s.saveJobsLocked(); err != nil {
		delete(s.jobs, cp.ID)
		return nil, err
	}
	return cloneJob(cp), nil
}

// UpdateJob replaces an existing job's fields and persists jobs.json.
func (s *Store) UpdateJob(id string, updated *model.Job) (*model.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	existing, ok := s.jobs[id]
	if !ok {
		return nil, ErrNotFound
	}

	cp := cloneJob(updated)
	cp.ID = id
	cp.CreatedAt = existing.CreatedAt
	cp.UpdatedAt = time.Now().UTC()
	if cp.ConcurrencyPolicy == "" {
		cp.ConcurrencyPolicy = "forbid"
	}
	if cp.TimeoutSeconds <= 0 {
		cp.TimeoutSeconds = 1800
	}
	if cp.Timezone == "" {
		cp.Timezone = "Local"
	}

	prev := existing
	s.jobs[id] = cp
	if err := s.saveJobsLocked(); err != nil {
		s.jobs[id] = prev
		return nil, err
	}
	return cloneJob(cp), nil
}

// DeleteJob removes a job by ID (historical runs remain inspectable).
func (s *Store) DeleteJob(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	prev, ok := s.jobs[id]
	if !ok {
		return ErrNotFound
	}
	delete(s.jobs, id)
	if err := s.saveJobsLocked(); err != nil {
		s.jobs[id] = prev
		return err
	}
	return nil
}

// SaveRun saves run metadata in memory and atomically to disk.
func (s *Store) SaveRun(r *model.Run) error {
	s.mu.Lock()
	cp := cloneRun(r)
	s.runs[cp.ID] = cp
	s.mu.Unlock()

	return writeJSONAtomic(s.RunMetaPath(cp.ID), cp)
}

// GetRun returns a single run by ID.
func (s *Store) GetRun(id string) (*model.Run, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.runs[id]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneRun(r), nil
}

// DeleteRun deletes a terminal run's metadata and event log from disk.
func (s *Store) DeleteRun(id string) error {
	s.mu.Lock()
	r, ok := s.runs[id]
	if !ok {
		s.mu.Unlock()
		return ErrNotFound
	}
	if !r.Status.IsTerminal() {
		s.mu.Unlock()
		return fmt.Errorf("cannot delete a running execution")
	}
	delete(s.runs, id)
	s.mu.Unlock()

	_ = os.Remove(s.RunMetaPath(id))
	_ = os.Remove(s.RunEventsPath(id))
	return nil
}

// ListRuns returns runs sorted newest-first, optionally filtered by jobID and limited.
func (s *Store) ListRuns(jobID string, limit int) []*model.Run {
	s.mu.RLock()
	defer s.mu.RUnlock()

	out := make([]*model.Run, 0, len(s.runs))
	for _, r := range s.runs {
		if jobID != "" && r.JobID != jobID {
			continue
		}
		out = append(out, cloneRun(r))
	}
	sort.Slice(out, func(i, k int) bool {
		if out[i].StartedAt.Equal(out[k].StartedAt) {
			return out[i].ID > out[k].ID
		}
		return out[i].StartedAt.After(out[k].StartedAt)
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// LatestRunForJob returns the most recent run for a given jobID, if any.
func (s *Store) LatestRunForJob(jobID string) *model.Run {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var latest *model.Run
	for _, r := range s.runs {
		if r.JobID != jobID {
			continue
		}
		if latest == nil || r.StartedAt.After(latest.StartedAt) {
			latest = r
		}
	}
	if latest == nil {
		return nil
	}
	return cloneRun(latest)
}

// RunMetaPath returns the JSON metadata file path for a run.
func (s *Store) RunMetaPath(runID string) string {
	return filepath.Join(s.runsDir, safeFilename(runID)+".json")
}

// RunEventsPath returns the NDJSON event log file path for a run.
func (s *Store) RunEventsPath(runID string) string {
	return filepath.Join(s.runsDir, safeFilename(runID)+".jsonl")
}

// NewRunID generates a sortable, unique run identifier.
func NewRunID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return fmt.Sprintf("run_%s_%s", time.Now().UTC().Format("20060102T150405Z"), hex.EncodeToString(b))
}

func generateJobID(name string, existing map[string]*model.Job) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			prevDash = false
		case !prevDash && b.Len() > 0:
			b.WriteByte('-')
			prevDash = true
		}
		if b.Len() >= 36 {
			break
		}
	}
	base := strings.Trim(b.String(), "-")
	if base == "" {
		base = "job"
	}
	if _, ok := existing[base]; !ok {
		return base
	}
	for i := 2; i < 1000; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if _, ok := existing[cand]; !ok {
			return cand
		}
	}
	rnd := make([]byte, 4)
	_, _ = rand.Read(rnd)
	return base + "-" + hex.EncodeToString(rnd)
}

func safeFilename(id string) string {
	return strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			return r
		}
		return '_'
	}, id)
}

func writeJSONAtomic(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal %s: %w", path, err)
	}
	data = append(data, '\n')
	tmp := path + ".tmp." + randomHex(4)
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("write temp %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename %s: %w", path, err)
	}
	return nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func cloneJob(j *model.Job) *model.Job {
	if j == nil {
		return nil
	}
	cp := *j
	if j.Skills != nil {
		cp.Skills = append([]string(nil), j.Skills...)
	}
	if j.ExtraArgs != nil {
		cp.ExtraArgs = append([]string(nil), j.ExtraArgs...)
	}
	if j.Env != nil {
		cp.Env = make(map[string]string, len(j.Env))
		for k, v := range j.Env {
			cp.Env[k] = v
		}
	}
	return &cp
}

func cloneRun(r *model.Run) *model.Run {
	if r == nil {
		return nil
	}
	cp := *r
	if r.FinishedAt != nil {
		t := *r.FinishedAt
		cp.FinishedAt = &t
	}
	if r.ExitCode != nil {
		c := *r.ExitCode
		cp.ExitCode = &c
	}
	if r.Command != nil {
		cp.Command = append([]string(nil), r.Command...)
	}
	if r.ToolCalls != nil {
		cp.ToolCalls = append([]model.ToolCallSummary(nil), r.ToolCalls...)
	}
	return &cp
}
