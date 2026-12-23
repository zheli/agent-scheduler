package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/zzz/agent-scheduler/internal/model"
	"github.com/zzz/agent-scheduler/internal/store"
)

var (
	ErrAlreadyRunning = errors.New("job already has an active run")
	ErrNotRunning     = errors.New("run is not currently active")
)

// Runner launches and monitors Pi agent executions, streaming JSONL events to disk and live subscribers.
type Runner struct {
	piBin    string
	store    *store.Store
	mu       sync.RWMutex
	active   map[string]*activeRun
	onChange func(*model.Run)
}

type activeRun struct {
	runID    string
	jobID    string
	cancel   func()
	canceled atomic.Bool
	timedOut atomic.Bool

	mu       sync.Mutex
	eventF   *os.File
	subs     map[chan []byte]struct{}
	done     bool
	closedCh chan struct{}
}

// New creates a Runner backed by the given Store and Pi executable path.
func New(piBin string, st *store.Store) *Runner {
	if strings.TrimSpace(piBin) == "" {
		piBin = "pi"
	}
	return &Runner{
		piBin:  piBin,
		store:  st,
		active: make(map[string]*activeRun),
	}
}

// PiBin returns the configured Pi binary path.
func (r *Runner) PiBin() string {
	return r.piBin
}

// SetOnChange registers an optional callback invoked when a run starts or finishes.
func (r *Runner) SetOnChange(fn func(*model.Run)) {
	r.mu.Lock()
	r.onChange = fn
	r.mu.Unlock()
}

// ActiveCount returns the total number of currently running jobs.
func (r *Runner) ActiveCount() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.active)
}

// ActiveCountForJob returns how many active runs currently belong to jobID.
func (r *Runner) ActiveCountForJob(jobID string) int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	n := 0
	for _, ar := range r.active {
		if ar.jobID == jobID {
			n++
		}
	}
	return n
}

// Start creates and starts a new execution for job asynchronously.
// When force is false and job.ConcurrencyPolicy != "allow", returns ErrAlreadyRunning if an active run exists.
func (r *Runner) Start(job *model.Job, trigger string, force bool) (*model.Run, error) {
	if job == nil {
		return nil, fmt.Errorf("job is nil")
	}

	cwd := ExpandPath(job.Cwd)
	if cwd == "" {
		home, _ := os.UserHomeDir()
		cwd = home
	}
	if cwd == "" {
		cwd = "."
	}
	info, err := os.Stat(cwd)
	if err != nil {
		return nil, fmt.Errorf("working directory %q: %w", cwd, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("working directory %q is not a directory", cwd)
	}

	args := BuildArgs(job)
	runID := store.NewRunID()
	now := time.Now().UTC()

	run := &model.Run{
		ID:        runID,
		JobID:     job.ID,
		JobName:   job.Name,
		Trigger:   trigger,
		Status:    model.RunStatusRunning,
		StartedAt: now,
		Cwd:       cwd,
		Model:     job.Model,
		Command:   append([]string{r.piBin}, args...),
		Prompt:    job.Prompt,
	}

	r.mu.Lock()
	if !force && job.ConcurrencyPolicy != "allow" {
		for _, ar := range r.active {
			if ar.jobID == job.ID {
				r.mu.Unlock()
				return nil, ErrAlreadyRunning
			}
		}
	}

	eventsPath := r.store.RunEventsPath(runID)
	eventF, err := os.OpenFile(eventsPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		r.mu.Unlock()
		return nil, fmt.Errorf("open run event log: %w", err)
	}

	baseCtx, baseCancel := context.WithCancel(context.Background())
	ar := &activeRun{
		runID:    runID,
		jobID:    job.ID,
		eventF:   eventF,
		subs:     make(map[chan []byte]struct{}),
		closedCh: make(chan struct{}),
	}
	ar.cancel = func() {
		ar.canceled.Store(true)
		baseCancel()
	}

	r.active[runID] = ar
	onChange := r.onChange
	r.mu.Unlock()

	if err := r.store.SaveRun(run); err != nil {
		r.cleanupActive(runID, ar)
		baseCancel()
		return nil, fmt.Errorf("save initial run: %w", err)
	}

	if onChange != nil {
		onChange(run)
	}

	cp := *run
	if run.Command != nil {
		cp.Command = append([]string(nil), run.Command...)
	}

	go r.execute(baseCtx, baseCancel, ar, job, run, args)

	return &cp, nil
}

// Cancel terminates an active run's process group cleanly.
func (r *Runner) Cancel(runID string) error {
	r.mu.RLock()
	ar, ok := r.active[runID]
	r.mu.RUnlock()
	if !ok {
		return ErrNotRunning
	}
	ar.cancel()
	return nil
}

// CancelAll cancels every currently active run.
func (r *Runner) CancelAll() {
	r.mu.RLock()
	list := make([]*activeRun, 0, len(r.active))
	for _, ar := range r.active {
		list = append(list, ar)
	}
	r.mu.RUnlock()
	for _, ar := range list {
		ar.cancel()
	}
}

// Wait blocks until the given run finishes (or returns immediately if not active).
func (r *Runner) Wait(runID string) {
	r.mu.RLock()
	ar, ok := r.active[runID]
	r.mu.RUnlock()
	if !ok {
		return
	}
	<-ar.closedCh
}

// WaitAll blocks until all currently active runs finish or ctx expires.
func (r *Runner) WaitAll(ctx context.Context) error {
	for {
		r.mu.RLock()
		var ch chan struct{}
		for _, ar := range r.active {
			ch = ar.closedCh
			break
		}
		r.mu.RUnlock()
		if ch == nil {
			return nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// ReadEvents reads all recorded JSONL event lines for a run from disk.
func (r *Runner) ReadEvents(runID string) ([][]byte, error) {
	return readJSONLinesFile(r.store.RunEventsPath(runID))
}

// Subscribe returns all past events for runID and, if the run is active, a channel of subsequent events.
// Events are guaranteed not to be duplicated or dropped between history and live stream.
func (r *Runner) Subscribe(runID string) (history [][]byte, ch <-chan []byte, unsubscribe func(), active bool, err error) {
	r.mu.RLock()
	ar, ok := r.active[runID]
	r.mu.RUnlock()

	if !ok {
		lines, readErr := readJSONLinesFile(r.store.RunEventsPath(runID))
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return nil, nil, func() {}, false, readErr
		}
		return lines, nil, func() {}, false, nil
	}

	ar.mu.Lock()
	defer ar.mu.Unlock()

	lines, readErr := readJSONLinesFile(r.store.RunEventsPath(runID))
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return nil, nil, func() {}, false, readErr
	}
	if ar.done {
		return lines, nil, func() {}, false, nil
	}

	subCh := make(chan []byte, 256)
	ar.subs[subCh] = struct{}{}
	unsub := func() {
		ar.mu.Lock()
		if _, exists := ar.subs[subCh]; exists {
			delete(ar.subs, subCh)
			close(subCh)
		}
		ar.mu.Unlock()
	}
	return lines, subCh, unsub, true, nil
}

func (r *Runner) execute(baseCtx context.Context, baseCancel context.CancelFunc, ar *activeRun, job *model.Job, run *model.Run, args []string) {
	defer baseCancel()
	defer r.cleanupActive(run.ID, ar)

	runCtx := baseCtx
	var timeoutCancel context.CancelFunc
	if job.TimeoutSeconds > 0 {
		runCtx, timeoutCancel = context.WithTimeout(baseCtx, time.Duration(job.TimeoutSeconds)*time.Second)
		defer timeoutCancel()
	}

	cmd := exec.Command(r.piBin, args...)
	cmd.Dir = run.Cwd
	cmd.Stdin = nil
	cmd.Env = buildEnv(job.Env)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		r.finishWithError(ar, run, fmt.Errorf("stdout pipe: %w", err))
		return
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		r.finishWithError(ar, run, fmt.Errorf("stderr pipe: %w", err))
		return
	}

	if err := cmd.Start(); err != nil {
		r.finishWithError(ar, run, fmt.Errorf("start %s: %w", r.piBin, err))
		return
	}

	// Process-group cancellation & timeout watchdog.
	procDone := make(chan struct{})
	go func() {
		select {
		case <-runCtx.Done():
			if !ar.canceled.Load() && errors.Is(runCtx.Err(), context.DeadlineExceeded) {
				ar.timedOut.Store(true)
			}
			pgid := cmd.Process.Pid
			_ = syscall.Kill(-pgid, syscall.SIGTERM)
			select {
			case <-procDone:
			case <-time.After(3 * time.Second):
				_ = syscall.Kill(-pgid, syscall.SIGKILL)
			}
		case <-procDone:
		}
	}()

	state := newRunState(run)
	var stateMu sync.Mutex
	var lastSave time.Time

	emitEvent := func(raw []byte, fromPiStdout bool) {
		line := bytes.TrimRight(raw, "\r\n")
		if len(line) == 0 {
			return
		}
		if fromPiStdout {
			if !json.Valid(line) {
				line = marshalSynthetic("stdout", string(line))
			}
		}

		ar.recordEvent(line)

		stateMu.Lock()
		changed := state.apply(line)
		shouldSave := changed && time.Since(lastSave) >= 400*time.Millisecond
		var snap *model.Run
		if shouldSave {
			lastSave = time.Now()
			snap = state.snapshot()
		}
		stateMu.Unlock()

		if snap != nil {
			_ = r.store.SaveRun(snap)
		}
	}

	var wg sync.WaitGroup
	wg.Add(2)

	// Read stdout strictly on LF boundaries (no 64KB bufio.Scanner cap, no Unicode line-sep splitting).
	go func() {
		defer wg.Done()
		reader := bufio.NewReaderSize(stdout, 64*1024)
		for {
			line, readErr := reader.ReadBytes('\n')
			if len(line) > 0 {
				emitEvent(line, true)
			}
			if readErr != nil {
				break
			}
		}
	}()

	// Read stderr and wrap as synthetic JSONL diagnostic events.
	go func() {
		defer wg.Done()
		reader := bufio.NewReaderSize(stderr, 16*1024)
		for {
			line, readErr := reader.ReadBytes('\n')
			if len(line) > 0 {
				text := strings.TrimRight(string(line), "\r\n")
				if text != "" {
					ev := marshalSynthetic("stderr", text)
					emitEvent(ev, false)
					stateMu.Lock()
					state.appendStderr(text)
					stateMu.Unlock()
				}
			}
			if readErr != nil {
				break
			}
		}
	}()

	wg.Wait()
	waitErr := cmd.Wait()
	close(procDone)

	finishedAt := time.Now().UTC()

	stateMu.Lock()
	finalRun := state.snapshot()
	lastAssistantStopReason := state.lastStopReason
	lastAssistantErr := state.lastAssistantErr
	stderrSummary := state.stderrSummary()
	stateMu.Unlock()

	finalRun.FinishedAt = &finishedAt
	finalRun.DurationMs = finishedAt.Sub(finalRun.StartedAt).Milliseconds()

	exitCode := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}
	finalRun.ExitCode = &exitCode

	switch {
	case ar.canceled.Load():
		finalRun.Status = model.RunStatusCanceled
		if finalRun.ErrorMessage == "" {
			finalRun.ErrorMessage = "run canceled by user"
		}
	case ar.timedOut.Load():
		finalRun.Status = model.RunStatusTimedOut
		finalRun.ErrorMessage = fmt.Sprintf("run timed out after %ds", job.TimeoutSeconds)
	case waitErr != nil:
		finalRun.Status = model.RunStatusFailed
		if finalRun.ErrorMessage == "" {
			if lastAssistantErr != "" {
				finalRun.ErrorMessage = lastAssistantErr
			} else if stderrSummary != "" {
				finalRun.ErrorMessage = stderrSummary
			} else {
				finalRun.ErrorMessage = fmt.Sprintf("process exited with code %d", exitCode)
			}
		}
	case lastAssistantStopReason == "error" && lastAssistantErr != "":
		finalRun.Status = model.RunStatusFailed
		finalRun.ErrorMessage = lastAssistantErr
	default:
		finalRun.Status = model.RunStatusSucceeded
	}

	_ = r.store.SaveRun(finalRun)

	r.mu.RLock()
	onChange := r.onChange
	r.mu.RUnlock()
	if onChange != nil {
		onChange(finalRun)
	}
}

func (r *Runner) finishWithError(ar *activeRun, run *model.Run, err error) {
	ev := marshalSynthetic("error", err.Error())
	ar.recordEvent(ev)

	now := time.Now().UTC()
	code := -1
	run.Status = model.RunStatusFailed
	run.FinishedAt = &now
	run.DurationMs = now.Sub(run.StartedAt).Milliseconds()
	run.ExitCode = &code
	run.ErrorMessage = err.Error()
	run.EventCount++

	_ = r.store.SaveRun(run)

	r.mu.RLock()
	onChange := r.onChange
	r.mu.RUnlock()
	if onChange != nil {
		onChange(run)
	}
}

func (ar *activeRun) recordEvent(line []byte) {
	cp := append([]byte(nil), line...)

	ar.mu.Lock()
	defer ar.mu.Unlock()

	if ar.eventF != nil {
		_, _ = ar.eventF.Write(cp)
		_, _ = ar.eventF.Write([]byte("\n"))
	}
	for ch := range ar.subs {
		select {
		case ch <- cp:
		default:
			// Drop oldest or skip if a slow client's buffer is completely full so Pi never stalls.
		}
	}
}

func (r *Runner) cleanupActive(runID string, ar *activeRun) {
	ar.mu.Lock()
	ar.done = true
	if ar.eventF != nil {
		_ = ar.eventF.Close()
		ar.eventF = nil
	}
	for ch := range ar.subs {
		delete(ar.subs, ch)
		close(ch)
	}
	ar.mu.Unlock()

	r.mu.Lock()
	delete(r.active, runID)
	r.mu.Unlock()

	close(ar.closedCh)
}

func buildEnv(extra map[string]string) []string {
	env := os.Environ()
	if len(extra) == 0 {
		return env
	}
	merged := make(map[string]string, len(env)+len(extra))
	for _, kv := range env {
		if idx := strings.IndexByte(kv, '='); idx > 0 {
			merged[kv[:idx]] = kv[idx+1:]
		}
	}
	for k, v := range extra {
		if strings.TrimSpace(k) != "" {
			merged[k] = v
		}
	}
	out := make([]string, 0, len(merged))
	for k, v := range merged {
		out = append(out, k+"="+v)
	}
	return out
}

func marshalSynthetic(evType, text string) []byte {
	b, _ := json.Marshal(struct {
		Type      string `json:"type"`
		Text      string `json:"text"`
		Timestamp int64  `json:"timestamp"`
	}{
		Type:      evType,
		Text:      text,
		Timestamp: time.Now().UnixMilli(),
	})
	return b
}

func readJSONLinesFile(path string) ([][]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var lines [][]byte
	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		line, readErr := reader.ReadBytes('\n')
		trimmed := bytes.TrimRight(line, "\r\n")
		if len(trimmed) > 0 {
			lines = append(lines, append([]byte(nil), trimmed...))
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return lines, readErr
		}
	}
	return lines, nil
}

// runState incrementally extracts structured metadata from Pi JSONL events.
type runState struct {
	run              model.Run
	toolIndex        map[string]int
	stderrLines      []string
	lastStopReason   string
	lastAssistantErr string
}

func newRunState(base *model.Run) *runState {
	cp := *base
	if base.Command != nil {
		cp.Command = append([]string(nil), base.Command...)
	}
	return &runState{
		run:       cp,
		toolIndex: make(map[string]int),
	}
}

func (s *runState) appendStderr(line string) {
	s.stderrLines = append(s.stderrLines, line)
	if len(s.stderrLines) > 12 {
		s.stderrLines = s.stderrLines[len(s.stderrLines)-12:]
	}
}

func (s *runState) stderrSummary() string {
	if len(s.stderrLines) == 0 {
		return ""
	}
	joined := strings.Join(s.stderrLines, "\n")
	if len(joined) > 600 {
		return joined[len(joined)-600:]
	}
	return joined
}

func (s *runState) snapshot() *model.Run {
	cp := s.run
	if s.run.Command != nil {
		cp.Command = append([]string(nil), s.run.Command...)
	}
	if s.run.ToolCalls != nil {
		cp.ToolCalls = append([]model.ToolCallSummary(nil), s.run.ToolCalls...)
	}
	return &cp
}

type piEventEnvelope struct {
	Type         string          `json:"type"`
	ID           string          `json:"id"`
	ToolCallID   string          `json:"toolCallId"`
	ToolName     string          `json:"toolName"`
	Args         json.RawMessage `json:"args"`
	IsError      bool            `json:"isError"`
	DurationMs   int64           `json:"durationMs"`
	ErrorMessage string          `json:"errorMessage"`
	FinalError   string          `json:"finalError"`
	Message      *piMessage      `json:"message"`
}

type piMessage struct {
	Role         string          `json:"role"`
	Model        string          `json:"model"`
	Provider     string          `json:"provider"`
	StopReason   string          `json:"stopReason"`
	ErrorMessage string          `json:"errorMessage"`
	Content      json.RawMessage `json:"content"`
	Usage        *piUsage        `json:"usage"`
}

type piUsage struct {
	Input       int64 `json:"input"`
	Output      int64 `json:"output"`
	CacheRead   int64 `json:"cacheRead"`
	CacheWrite  int64 `json:"cacheWrite"`
	TotalTokens int64 `json:"totalTokens"`
	Cost        struct {
		Total float64 `json:"total"`
	} `json:"cost"`
}

type piContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func (s *runState) apply(line []byte) bool {
	s.run.EventCount++

	var ev piEventEnvelope
	if err := json.Unmarshal(line, &ev); err != nil {
		return false
	}

	switch ev.Type {
	case "session":
		if ev.ID != "" {
			s.run.PiSessionID = ev.ID
			return true
		}

	case "message_end":
		if ev.Message != nil && ev.Message.Role == "assistant" {
			if ev.Message.Model != "" {
				if ev.Message.Provider != "" && !strings.Contains(ev.Message.Model, "/") {
					s.run.Model = ev.Message.Provider + "/" + ev.Message.Model
				} else {
					s.run.Model = ev.Message.Model
				}
			}
			s.lastStopReason = ev.Message.StopReason
			s.lastAssistantErr = ev.Message.ErrorMessage
			if txt := extractAssistantText(ev.Message.Content); txt != "" {
				s.run.FinalText = txt
			}
			if u := ev.Message.Usage; u != nil {
				s.run.Usage.Input += u.Input
				s.run.Usage.Output += u.Output
				s.run.Usage.CacheRead += u.CacheRead
				s.run.Usage.CacheWrite += u.CacheWrite
				s.run.Usage.TotalTokens += u.TotalTokens
				s.run.Usage.CostTotal += u.Cost.Total
			}
			return true
		}

	case "tool_execution_start":
		summary := summarizeToolArgs(ev.ToolName, ev.Args)
		tc := model.ToolCallSummary{
			ID:      ev.ToolCallID,
			Name:    ev.ToolName,
			Summary: summary,
			Status:  "running",
		}
		if idx, ok := s.toolIndex[ev.ToolCallID]; ok && ev.ToolCallID != "" {
			s.run.ToolCalls[idx] = tc
		} else {
			if ev.ToolCallID != "" {
				s.toolIndex[ev.ToolCallID] = len(s.run.ToolCalls)
			}
			s.run.ToolCalls = append(s.run.ToolCalls, tc)
		}
		return true

	case "tool_execution_end":
		status := "ok"
		if ev.IsError {
			status = "error"
		}
		if idx, ok := s.toolIndex[ev.ToolCallID]; ok {
			s.run.ToolCalls[idx].Status = status
			s.run.ToolCalls[idx].DurationMs = ev.DurationMs
		} else {
			s.run.ToolCalls = append(s.run.ToolCalls, model.ToolCallSummary{
				ID:         ev.ToolCallID,
				Name:       ev.ToolName,
				Status:     status,
				DurationMs: ev.DurationMs,
			})
		}
		return true

	case "auto_retry_end":
		if ev.FinalError != "" {
			s.lastAssistantErr = ev.FinalError
			return true
		}
	}

	return false
}

func extractAssistantText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var asStr string
	if err := json.Unmarshal(raw, &asStr); err == nil {
		return strings.TrimSpace(asStr)
	}
	var blocks []piContentBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n\n"))
}

func summarizeToolArgs(toolName string, raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return truncate(strings.TrimSpace(string(raw)), 100)
	}
	for _, key := range []string{"command", "path", "file_path", "pattern", "query", "url"} {
		if v, ok := m[key]; ok {
			if str, ok := v.(string); ok && strings.TrimSpace(str) != "" {
				return truncate(strings.TrimSpace(str), 120)
			}
		}
	}
	return truncate(strings.TrimSpace(string(raw)), 100)
}

func truncate(s string, max int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) <= max {
		return s
	}
	return s[:max-1] + "…"
}
