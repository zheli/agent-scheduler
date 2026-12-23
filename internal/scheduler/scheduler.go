package scheduler

import (
	"errors"
	"log"
	"sync"
	"time"

	"github.com/zzz/agent-scheduler/internal/cron"
	"github.com/zzz/agent-scheduler/internal/model"
	"github.com/zzz/agent-scheduler/internal/runner"
	"github.com/zzz/agent-scheduler/internal/store"
)

type trackedSchedule struct {
	sig    string
	sched  *cron.Schedule
	loc    *time.Location
	nextAt time.Time
}

// Scheduler evaluates enabled jobs' cron schedules and launches runs via Runner.
type Scheduler struct {
	store   *store.Store
	runner  *runner.Runner
	logger  *log.Logger
	nowFunc func() time.Time

	mu       sync.Mutex
	tracked  map[string]*trackedSchedule
	reloadCh chan struct{}
	stopCh   chan struct{}
	doneCh   chan struct{}
	started  bool
}

// New creates a Scheduler backed by st and r.
func New(st *store.Store, r *runner.Runner, logger *log.Logger) *Scheduler {
	if logger == nil {
		logger = log.Default()
	}
	return &Scheduler{
		store:    st,
		runner:   r,
		logger:   logger,
		nowFunc:  time.Now,
		tracked:  make(map[string]*trackedSchedule),
		reloadCh: make(chan struct{}, 1),
		stopCh:   make(chan struct{}),
		doneCh:   make(chan struct{}),
	}
}

// Start begins the background scheduling loop.
func (s *Scheduler) Start() {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.syncLocked(s.nowFunc())
	s.mu.Unlock()

	go s.loop()
}

// Stop halts the background scheduling loop and waits for it to exit.
func (s *Scheduler) Stop() {
	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return
	}
	s.started = false
	close(s.stopCh)
	s.mu.Unlock()
	<-s.doneCh
}

// Reload notifies the scheduler to re-read jobs from the store immediately.
func (s *Scheduler) Reload() {
	s.mu.Lock()
	s.syncLocked(s.nowFunc())
	started := s.started
	s.mu.Unlock()

	if !started {
		return
	}
	select {
	case s.reloadCh <- struct{}{}:
	default:
	}
}

// TriggerNow launches a job immediately with trigger="manual".
func (s *Scheduler) TriggerNow(jobID string, force bool) (*model.Run, error) {
	job, err := s.store.GetJob(jobID)
	if err != nil {
		return nil, err
	}
	return s.runner.Start(job, "manual", force)
}

// NextRunAt returns the next scheduled run time for job, or nil if disabled/invalid.
func (s *Scheduler) NextRunAt(job *model.Job) *time.Time {
	if job == nil || !job.Enabled {
		return nil
	}
	s.mu.Lock()
	if ts, ok := s.tracked[job.ID]; ok && ts.sig == jobSignature(job) && !ts.nextAt.IsZero() {
		t := ts.nextAt
		s.mu.Unlock()
		return &t
	}
	s.mu.Unlock()

	sched, err := cron.Parse(job.Schedule)
	if err != nil {
		return nil
	}
	loc, err := cron.LoadLocation(job.Timezone)
	if err != nil {
		return nil
	}
	nxt := sched.Next(s.nowFunc(), loc)
	if nxt.IsZero() {
		return nil
	}
	return &nxt
}

// JobSummaries returns all jobs enriched with nextRunAt, lastRun, and activeRuns.
func (s *Scheduler) JobSummaries() []model.JobSummary {
	jobs := s.store.ListJobs()
	out := make([]model.JobSummary, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, model.JobSummary{
			Job:        *j,
			NextRunAt:  s.NextRunAt(j),
			LastRun:    s.store.LatestRunForJob(j.ID),
			ActiveRuns: s.runner.ActiveCountForJob(j.ID),
		})
	}
	return out
}

// JobSummary returns a single enriched job summary.
func (s *Scheduler) JobSummary(id string) (*model.JobSummary, error) {
	j, err := s.store.GetJob(id)
	if err != nil {
		return nil, err
	}
	return &model.JobSummary{
		Job:        *j,
		NextRunAt:  s.NextRunAt(j),
		LastRun:    s.store.LatestRunForJob(j.ID),
		ActiveRuns: s.runner.ActiveCountForJob(j.ID),
	}, nil
}

func (s *Scheduler) loop() {
	defer close(s.doneCh)

	for {
		now := s.nowFunc()
		dueIDs, nextWake := s.collectDueAndNextWake(now)

		for _, jobID := range dueIDs {
			s.fireScheduled(jobID)
		}

		if nextWake.IsZero() {
			select {
			case <-s.reloadCh:
			case <-s.stopCh:
				return
			}
			continue
		}

		wait := time.Until(nextWake)
		if s.nowFunc != nil {
			wait = nextWake.Sub(s.nowFunc())
		}
		if wait < 0 {
			wait = 0
		}

		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-s.reloadCh:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		case <-s.stopCh:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return
		}
	}
}

func (s *Scheduler) collectDueAndNextWake(now time.Time) ([]string, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var due []string
	var earliest time.Time

	for id, ts := range s.tracked {
		if ts.nextAt.IsZero() {
			continue
		}
		if !ts.nextAt.After(now) {
			due = append(due, id)
			// Advance nextAt strictly past now so we never double-fire.
			ts.nextAt = ts.sched.Next(now, ts.loc)
		}
		if !ts.nextAt.IsZero() && (earliest.IsZero() || ts.nextAt.Before(earliest)) {
			earliest = ts.nextAt
		}
	}

	return due, earliest
}

func (s *Scheduler) fireScheduled(jobID string) {
	job, err := s.store.GetJob(jobID)
	if err != nil || !job.Enabled {
		return
	}
	run, err := s.runner.Start(job, "schedule", false)
	if err != nil {
		if errors.Is(err, runner.ErrAlreadyRunning) {
			s.logger.Printf("scheduler: skipping job %q (%s): previous run still active", job.Name, job.ID)
			return
		}
		s.logger.Printf("scheduler: failed to start job %q (%s): %v", job.Name, job.ID, err)
		return
	}
	s.logger.Printf("scheduler: started scheduled run %s for job %q (%s)", run.ID, job.Name, job.ID)
}

func (s *Scheduler) syncLocked(now time.Time) {
	jobs := s.store.ListJobs()
	nextTracked := make(map[string]*trackedSchedule, len(jobs))

	for _, j := range jobs {
		if !j.Enabled {
			continue
		}
		sig := jobSignature(j)
		if prev, ok := s.tracked[j.ID]; ok && prev.sig == sig && !prev.nextAt.IsZero() {
			nextTracked[j.ID] = prev
			continue
		}
		sched, err := cron.Parse(j.Schedule)
		if err != nil {
			s.logger.Printf("scheduler: invalid schedule %q for job %s: %v", j.Schedule, j.ID, err)
			continue
		}
		loc, err := cron.LoadLocation(j.Timezone)
		if err != nil {
			s.logger.Printf("scheduler: invalid timezone %q for job %s: %v", j.Timezone, j.ID, err)
			continue
		}
		nextTracked[j.ID] = &trackedSchedule{
			sig:    sig,
			sched:  sched,
			loc:    loc,
			nextAt: sched.Next(now, loc),
		}
	}

	s.tracked = nextTracked
}

func jobSignature(j *model.Job) string {
	return j.Schedule + "\x00" + j.Timezone
}
