package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zzz/agent-scheduler/internal/model"
	"github.com/zzz/agent-scheduler/internal/runner"
	"github.com/zzz/agent-scheduler/internal/scheduler"
	"github.com/zzz/agent-scheduler/internal/store"
)

func setupTestServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	fakePi := filepath.Join(t.TempDir(), "fake-pi")
	script := `#!/usr/bin/env bash
if [[ "${1:-}" == "--version" ]]; then echo "1.10.0-fake"; exit 0; fi
if [[ "${1:-}" == "--list-models" ]]; then
  echo "provider  model  context  max-out  thinking  images"
  echo "test      m1     200K     64K      yes       no"
  exit 0
fi
echo '{"type":"session","id":"sess-http-1"}'
echo '{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"Hello from fake pi"}]}}'
echo '{"type":"agent_settled","aborted":false}'
`
	if err := os.WriteFile(fakePi, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake pi: %v", err)
	}

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r := runner.New(fakePi, st)
	sched := scheduler.New(st, r, log.New(io.Discard, "", 0))
	sched.Start()
	t.Cleanup(sched.Stop)

	srv := New(st, r, sched)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, t.TempDir()
}

func TestAPICrudRunAndSSEStream(t *testing.T) {
	ts, workDir := setupTestServer(t)

	// 1. Embedded Web UI serves HTML/CSS/JS
	for _, p := range []string{"/", "/app.css", "/app.js"} {
		resp, err := http.Get(ts.URL + p)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s failed: resp=%v err=%v", p, resp, err)
		}
		resp.Body.Close()
	}

	// 2. Status & Pi Models & Cron Preview
	resp, err := http.Get(ts.URL + "/api/status")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/status: %v", err)
	}
	var stBody map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&stBody)
	resp.Body.Close()
	if stBody["piVersion"] != "1.10.0-fake" {
		t.Fatalf("unexpected piVersion: %v", stBody["piVersion"])
	}

	previewResp, err := http.Post(ts.URL+"/api/cron/preview", "application/json", strings.NewReader(`{"schedule":"30 3 * * *","timezone":"UTC","count":3}`))
	if err != nil || previewResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/cron/preview failed: %v", err)
	}
	var preview map[string]any
	_ = json.NewDecoder(previewResp.Body).Decode(&preview)
	previewResp.Body.Close()
	if preview["valid"] != true || len(preview["nextRuns"].([]any)) != 3 {
		t.Fatalf("unexpected cron preview: %+v", preview)
	}

	// 3. Create Job
	createPayload, _ := json.Marshal(map[string]any{
		"name":     "API Test Job",
		"enabled":  false,
		"schedule": "0 4 * * *",
		"timezone": "UTC",
		"cwd":      workDir,
		"prompt":   "Say hello",
	})
	cResp, err := http.Post(ts.URL+"/api/jobs", "application/json", bytes.NewReader(createPayload))
	if err != nil || cResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/jobs: status=%v err=%v", cResp.StatusCode, err)
	}
	var created model.JobSummary
	_ = json.NewDecoder(cResp.Body).Decode(&created)
	cResp.Body.Close()
	if created.ID == "" || created.Enabled {
		t.Fatalf("unexpected created job: %+v", created)
	}

	// 4. Toggle Job enabled
	tResp, err := http.Post(ts.URL+"/api/jobs/"+created.ID+"/toggle", "application/json", strings.NewReader(`{"enabled":true}`))
	if err != nil || tResp.StatusCode != http.StatusOK {
		t.Fatalf("POST toggle: %v", err)
	}
	var toggled model.JobSummary
	_ = json.NewDecoder(tResp.Body).Decode(&toggled)
	tResp.Body.Close()
	if !toggled.Enabled || toggled.NextRunAt == nil {
		t.Fatalf("expected enabled job with NextRunAt, got %+v", toggled)
	}

	// 5. Trigger Run Now
	runResp, err := http.Post(ts.URL+"/api/jobs/"+created.ID+"/run", "application/json", nil)
	if err != nil || runResp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST run: status=%v err=%v", runResp.StatusCode, err)
	}
	var startedRun model.Run
	_ = json.NewDecoder(runResp.Body).Decode(&startedRun)
	runResp.Body.Close()

	// 6. Stream SSE until event: done
	sseResp, err := http.Get(ts.URL + "/api/runs/" + startedRun.ID + "/stream")
	if err != nil || sseResp.StatusCode != http.StatusOK {
		t.Fatalf("GET stream: %v", err)
	}
	defer sseResp.Body.Close()

	var sawDone bool
	var piEvents int
	var doneRun model.Run
	sc := bufio.NewScanner(sseResp.Body)
	var curEvent string
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "event: ") {
			curEvent = strings.TrimPrefix(line, "event: ")
		} else if strings.HasPrefix(line, "data: ") {
			payload := strings.TrimPrefix(line, "data: ")
			if curEvent == "pi" {
				piEvents++
			} else if curEvent == "done" {
				sawDone = true
				_ = json.Unmarshal([]byte(payload), &doneRun)
				break
			}
		}
	}
	if !sawDone {
		t.Fatalf("SSE stream ended without event: done")
	}
	if piEvents < 3 {
		t.Fatalf("expected >= 3 pi events, got %d", piEvents)
	}
	if doneRun.Status != model.RunStatusSucceeded || doneRun.FinalText != "Hello from fake pi" {
		t.Fatalf("unexpected doneRun: %+v", doneRun)
	}

	// 7. Fetch recorded events endpoint
	evResp, err := http.Get(ts.URL + "/api/runs/" + startedRun.ID + "/events")
	if err != nil || evResp.StatusCode != http.StatusOK {
		t.Fatalf("GET events: %v", err)
	}
	var evBody struct {
		Events []json.RawMessage `json:"events"`
	}
	_ = json.NewDecoder(evResp.Body).Decode(&evBody)
	evResp.Body.Close()
	if len(evBody.Events) != piEvents {
		t.Fatalf("events count = %d, want %d", len(evBody.Events), piEvents)
	}
}
