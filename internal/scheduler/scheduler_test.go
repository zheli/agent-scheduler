package scheduler

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zzz/agent-scheduler/internal/model"
	"github.com/zzz/agent-scheduler/internal/runner"
	"github.com/zzz/agent-scheduler/internal/store"
)

func TestSchedulerFiresDueJobAndReloads(t *testing.T) {
	fakePi := filepath.Join(t.TempDir(), "fake-pi")
	script := "#!/usr/bin/env bash\necho '{\"type\":\"message_end\",\"message\":{\"role\":\"assistant\",\"stopReason\":\"stop\",\"content\":[{\"type\":\"text\",\"text\":\"scheduled ok\"}]}}'\n"
	if err := os.WriteFile(fakePi, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake pi: %v", err)
	}

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r := runner.New(fakePi, st)
	sched := New(st, r, log.New(io.Discard, "", 0))

	job, err := st.CreateJob(&model.Job{
		Name:     "Every Minute",
		Enabled:  true,
		Schedule: "* * * * *",
		Timezone: "UTC",
		Cwd:      t.TempDir(),
		Prompt:   "hello",
	})
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}

	// Point scheduler's clock 50ms before the next minute boundary so the job fires quickly!
	now := time.Now().UTC()
	nextMin := now.Truncate(time.Minute).Add(time.Minute)
	offset := nextMin.Add(-60 * time.Millisecond).Sub(now)
	sched.nowFunc = func() time.Time { return time.Now().UTC().Add(offset) }

	sched.Start()
	defer sched.Stop()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		runs := st.ListRuns(job.ID, 10)
		if len(runs) >= 1 && runs[0].Status == model.RunStatusSucceeded {
			if runs[0].Trigger != "schedule" {
				t.Fatalf("Trigger = %q, want schedule", runs[0].Trigger)
			}
			if runs[0].FinalText != "scheduled ok" {
				t.Fatalf("FinalText = %q, want scheduled ok", runs[0].FinalText)
			}
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for scheduled run to execute and succeed")
}

func TestSchedulerSummaries(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r := runner.New("pi", st)
	sched := New(st, r, log.New(io.Discard, "", 0))

	enabledJob, _ := st.CreateJob(&model.Job{
		Name:     "Enabled",
		Enabled:  true,
		Schedule: "30 3 * * *",
		Cwd:      t.TempDir(),
		Prompt:   "hi",
	})
	disabledJob, _ := st.CreateJob(&model.Job{
		Name:     "Disabled",
		Enabled:  false,
		Schedule: "30 3 * * *",
		Cwd:      t.TempDir(),
		Prompt:   "hi",
	})

	summaries := sched.JobSummaries()
	if len(summaries) != 2 {
		t.Fatalf("got %d summaries, want 2", len(summaries))
	}
	for _, s := range summaries {
		if s.ID == enabledJob.ID && s.NextRunAt == nil {
			t.Errorf("enabled job missing NextRunAt")
		}
		if s.ID == disabledJob.ID && s.NextRunAt != nil {
			t.Errorf("disabled job should have nil NextRunAt")
		}
	}
}
