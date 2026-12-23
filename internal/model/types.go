package model

import "time"

// Job defines a scheduled Pi agent job.
type Job struct {
	ID                 string            `json:"id"`
	Name               string            `json:"name"`
	Description        string            `json:"description,omitempty"`
	Enabled            bool              `json:"enabled"`
	Schedule           string            `json:"schedule"`
	Timezone           string            `json:"timezone,omitempty"`
	Cwd                string            `json:"cwd"`
	Prompt             string            `json:"prompt"`
	Model              string            `json:"model,omitempty"`
	Thinking           string            `json:"thinking,omitempty"`
	AppendSystemPrompt string            `json:"appendSystemPrompt,omitempty"`
	Skills             []string          `json:"skills,omitempty"`
	Tools              string            `json:"tools,omitempty"`
	ExcludeTools       string            `json:"excludeTools,omitempty"`
	NoSession          bool              `json:"noSession,omitempty"`
	ApproveProject     bool              `json:"approveProject,omitempty"`
	ExtraArgs          []string          `json:"extraArgs,omitempty"`
	Env                map[string]string `json:"env,omitempty"`
	TimeoutSeconds     int               `json:"timeoutSeconds,omitempty"`
	ConcurrencyPolicy  string            `json:"concurrencyPolicy,omitempty"` // "forbid" (default) or "allow"
	CreatedAt          time.Time         `json:"createdAt"`
	UpdatedAt          time.Time         `json:"updatedAt"`
}

// JobSummary enriches a Job with computed schedule and latest-run info for API responses.
type JobSummary struct {
	Job
	NextRunAt  *time.Time `json:"nextRunAt,omitempty"`
	LastRun    *Run       `json:"lastRun,omitempty"`
	ActiveRuns int        `json:"activeRuns"`
}

// RunStatus enumerates execution states for a job run.
type RunStatus string

const (
	RunStatusRunning     RunStatus = "running"
	RunStatusSucceeded   RunStatus = "succeeded"
	RunStatusFailed      RunStatus = "failed"
	RunStatusCanceled    RunStatus = "canceled"
	RunStatusTimedOut    RunStatus = "timed_out"
	RunStatusInterrupted RunStatus = "interrupted"
)

// IsTerminal reports whether a run status is final.
func (s RunStatus) IsTerminal() bool {
	return s != RunStatusRunning
}

// Usage captures token and cost metrics reported by Pi.
type Usage struct {
	Input       int64   `json:"input,omitempty"`
	Output      int64   `json:"output,omitempty"`
	CacheRead   int64   `json:"cacheRead,omitempty"`
	CacheWrite  int64   `json:"cacheWrite,omitempty"`
	TotalTokens int64   `json:"totalTokens,omitempty"`
	CostTotal   float64 `json:"costTotal,omitempty"`
}

// ToolCallSummary records a tool invocation observed in a Pi run.
type ToolCallSummary struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Summary    string `json:"summary,omitempty"`
	Status     string `json:"status"` // "running", "ok", "error"
	DurationMs int64  `json:"durationMs,omitempty"`
}

// Run represents a single execution of a Job.
type Run struct {
	ID           string            `json:"id"`
	JobID        string            `json:"jobId"`
	JobName      string            `json:"jobName"`
	Trigger      string            `json:"trigger"` // "schedule" or "manual"
	Status       RunStatus         `json:"status"`
	StartedAt    time.Time         `json:"startedAt"`
	FinishedAt   *time.Time        `json:"finishedAt,omitempty"`
	DurationMs   int64             `json:"durationMs,omitempty"`
	ExitCode     *int              `json:"exitCode,omitempty"`
	PiSessionID  string            `json:"piSessionId,omitempty"`
	Cwd          string            `json:"cwd"`
	Model        string            `json:"model,omitempty"`
	Command      []string          `json:"command,omitempty"`
	Prompt       string            `json:"prompt,omitempty"`
	FinalText    string            `json:"finalText,omitempty"`
	ErrorMessage string            `json:"errorMessage,omitempty"`
	Usage        Usage             `json:"usage,omitempty"`
	ToolCalls    []ToolCallSummary `json:"toolCalls,omitempty"`
	EventCount   int               `json:"eventCount"`
}

// PiModel describes an available model returned by `pi --list-models`.
type PiModel struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	ID       string `json:"id"`
	Context  string `json:"context,omitempty"`
	MaxOut   string `json:"maxOut,omitempty"`
	Thinking bool   `json:"thinking"`
	Images   bool   `json:"images"`
}
