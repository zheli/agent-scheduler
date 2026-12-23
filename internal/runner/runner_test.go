package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zzz/agent-scheduler/internal/model"
	"github.com/zzz/agent-scheduler/internal/store"
)

func writeFakePi(t *testing.T, script string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "fake-pi")
	if err := os.WriteFile(p, []byte("#!/usr/bin/env bash\nset -euo pipefail\n"+script), 0o755); err != nil {
		t.Fatalf("write fake pi: %v", err)
	}
	return p
}

func TestBuildArgs(t *testing.T) {
	job := &model.Job{
		Prompt:             "- leading dash prompt",
		Model:              "anthropic/claude-sonnet",
		Thinking:           "high",
		AppendSystemPrompt: "Be concise",
		Skills:             []string{"/tmp/skill-a"},
		Tools:              "read,grep",
		ExcludeTools:       "bash",
		NoSession:          true,
		ApproveProject:     true,
		ExtraArgs:          []string{"--offline"},
	}
	args := BuildArgs(job)
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--mode json",
		"--model anthropic/claude-sonnet",
		"--thinking high",
		"--append-system-prompt Be concise",
		"--skill /tmp/skill-a",
		"--tools read,grep",
		"--exclude-tools bash",
		"--no-session",
		"--approve",
		"--offline",
		"-- - leading dash prompt",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("BuildArgs missing %q in %q", want, joined)
		}
	}
}

func TestRunnerSuccessStreamingAndMetadata(t *testing.T) {
	fakePi := writeFakePi(t, `
if [[ "${1:-}" == "--version" ]]; then
  echo "1.10.0-test"
  exit 0
fi
if [[ "${1:-}" == "--list-models" ]]; then
  echo "provider     model           context  max-out  thinking  images"
  echo "antigravity  gemini-4-neon   1M       65.5K    yes       yes"
  exit 0
fi
echo '{"type":"session","version":3,"id":"sess-abc-123","cwd":"/tmp"}'
echo '{"type":"agent_start"}'
echo '{"type":"tool_execution_start","toolCallId":"tc1","toolName":"bash","args":{"command":"ls -la"}}'
sleep 0.05
echo '{"type":"tool_execution_end","toolCallId":"tc1","toolName":"bash","result":{"content":[{"type":"text","text":"ok"}]},"isError":false,"durationMs":42}'
echo '{"type":"message_end","message":{"role":"assistant","provider":"antigravity","model":"gemini-4-neon","stopReason":"stop","content":[{"type":"text","text":"Reflection complete."}],"usage":{"input":120,"output":30,"cacheRead":10,"cacheWrite":0,"totalTokens":160,"cost":{"total":0.0042}}}}'
echo 'diagnostic warning on stderr' >&2
echo '{"type":"agent_settled","aborted":false}'
`)

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r := New(fakePi, st)

	ver, err := PiVersion(context.Background(), fakePi)
	if err != nil || ver != "1.10.0-test" {
		t.Fatalf("PiVersion = (%q, %v), want 1.10.0-test", ver, err)
	}
	models, err := ListModels(context.Background(), fakePi)
	if err != nil || len(models) != 1 || models[0].ID != "antigravity/gemini-4-neon" || !models[0].Thinking {
		t.Fatalf("ListModels = (%+v, %v)", models, err)
	}

	job := &model.Job{
		ID:                "reflect",
		Name:              "Reflect",
		Cwd:               t.TempDir(),
		Prompt:            "Inspect sessions",
		TimeoutSeconds:    30,
		ConcurrencyPolicy: "forbid",
	}

	run, err := r.Start(job, "manual", false)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Subscribe while running and collect all history + live events
	hist, ch, unsub, active, err := r.Subscribe(run.ID)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer unsub()

	totalEvents := len(hist)
	if active {
		for range ch {
			totalEvents++
		}
	}
	r.Wait(run.ID)

	finalRun, err := st.GetRun(run.ID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if finalRun.Status != model.RunStatusSucceeded {
		t.Fatalf("Status = %q, want succeeded (err=%q)", finalRun.Status, finalRun.ErrorMessage)
	}
	if finalRun.PiSessionID != "sess-abc-123" {
		t.Fatalf("PiSessionID = %q, want sess-abc-123", finalRun.PiSessionID)
	}
	if finalRun.FinalText != "Reflection complete." {
		t.Fatalf("FinalText = %q, want Reflection complete.", finalRun.FinalText)
	}
	if finalRun.Usage.TotalTokens != 160 || finalRun.Usage.Input != 120 {
		t.Fatalf("Usage = %+v", finalRun.Usage)
	}
	if len(finalRun.ToolCalls) != 1 || finalRun.ToolCalls[0].Status != "ok" || finalRun.ToolCalls[0].DurationMs != 42 {
		t.Fatalf("ToolCalls = %+v", finalRun.ToolCalls)
	}
	if totalEvents != finalRun.EventCount || totalEvents < 7 {
		t.Fatalf("expected all %d events delivered via Subscribe, got %d", finalRun.EventCount, totalEvents)
	}
}

func TestRunnerCancelAndTimeout(t *testing.T) {
	fakePi := writeFakePi(t, `
echo '{"type":"session","id":"sess-slow"}'
sleep 30
`)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r := New(fakePi, st)

	// 1. Test Cancel + ConcurrencyPolicy forbid
	job := &model.Job{
		ID:                "slow-job",
		Name:              "Slow",
		Cwd:               t.TempDir(),
		Prompt:            "wait",
		TimeoutSeconds:    60,
		ConcurrencyPolicy: "forbid",
	}
	run, err := r.Start(job, "manual", false)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := r.Start(job, "schedule", false); err != ErrAlreadyRunning {
		t.Fatalf("expected ErrAlreadyRunning for concurrent start, got %v", err)
	}

	time.Sleep(80 * time.Millisecond)
	if err := r.Cancel(run.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	r.Wait(run.ID)

	got, _ := st.GetRun(run.ID)
	if got.Status != model.RunStatusCanceled {
		t.Fatalf("Status = %q, want canceled", got.Status)
	}

	// 2. Test Timeout
	jobTimeout := &model.Job{
		ID:             "timeout-job",
		Name:           "Timeout",
		Cwd:            t.TempDir(),
		Prompt:         "wait",
		TimeoutSeconds: 1,
	}
	run2, err := r.Start(jobTimeout, "manual", false)
	if err != nil {
		t.Fatalf("Start timeout job: %v", err)
	}
	r.Wait(run2.ID)
	got2, _ := st.GetRun(run2.ID)
	if got2.Status != model.RunStatusTimedOut {
		t.Fatalf("Status = %q, want timed_out", got2.Status)
	}
}
