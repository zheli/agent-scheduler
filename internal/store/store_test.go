package store

import (
	"testing"
	"time"

	"github.com/zzz/agent-scheduler/internal/model"
)

func TestStoreJobCRUDAndSeed(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	if err := st.SeedDefaultJobs(); err != nil {
		t.Fatalf("SeedDefaultJobs: %v", err)
	}
	if len(st.ListJobs()) != 1 {
		t.Fatalf("expected 1 seeded job, got %d", len(st.ListJobs()))
	}
	// Second seed must be a no-op
	if err := st.SeedDefaultJobs(); err != nil {
		t.Fatalf("second SeedDefaultJobs: %v", err)
	}
	if len(st.ListJobs()) != 1 {
		t.Fatalf("expected 1 job after second seed, got %d", len(st.ListJobs()))
	}

	created, err := st.CreateJob(&model.Job{
		Name:     "Nightly Reflect",
		Enabled:  true,
		Schedule: "0 2 * * *",
		Cwd:      dir,
		Prompt:   "Reflect on sessions",
	})
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	if created.ID != "nightly-reflect" {
		t.Fatalf("unexpected generated ID: %q", created.ID)
	}

	created.Prompt = "Updated prompt"
	updated, err := st.UpdateJob(created.ID, created)
	if err != nil {
		t.Fatalf("UpdateJob: %v", err)
	}
	if updated.Prompt != "Updated prompt" {
		t.Fatalf("prompt not updated: %q", updated.Prompt)
	}

	// Reopen from disk to verify persistence
	st2, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	got, err := st2.GetJob(created.ID)
	if err != nil {
		t.Fatalf("GetJob after reopen: %v", err)
	}
	if got.Prompt != "Updated prompt" {
		t.Fatalf("persisted prompt = %q, want Updated prompt", got.Prompt)
	}

	if err := st2.DeleteJob(created.ID); err != nil {
		t.Fatalf("DeleteJob: %v", err)
	}
	if _, err := st2.GetJob(created.ID); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}

func TestStoreCrashReconciliationAndDeleteRun(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	run := &model.Run{
		ID:        NewRunID(),
		JobID:     "job-1",
		JobName:   "Job 1",
		Trigger:   "manual",
		Status:    model.RunStatusRunning,
		StartedAt: time.Now().UTC().Add(-2 * time.Minute),
		Cwd:       dir,
	}
	if err := st.SaveRun(run); err != nil {
		t.Fatalf("SaveRun: %v", err)
	}

	// Cannot delete running run
	if err := st.DeleteRun(run.ID); err == nil {
		t.Fatalf("expected error deleting running run")
	}

	// Reopening store must reconcile "running" -> "interrupted"
	st2, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	got, err := st2.GetRun(run.ID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if got.Status != model.RunStatusInterrupted {
		t.Fatalf("reconciled status = %q, want %q", got.Status, model.RunStatusInterrupted)
	}
	if got.FinishedAt == nil {
		t.Fatalf("expected FinishedAt to be populated on interrupted run")
	}

	// Now terminal run can be deleted
	if err := st2.DeleteRun(run.ID); err != nil {
		t.Fatalf("DeleteRun: %v", err)
	}
	if _, err := st2.GetRun(run.ID); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}
