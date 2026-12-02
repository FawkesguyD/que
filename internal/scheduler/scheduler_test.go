package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"dutybot/internal/config"
	"dutybot/internal/core"
)

// Reusing this fake across Scheduler instances models a restart without losing
// persisted cursor, claims, or idempotent lesson effects.
type schedulerTestStore struct {
	cursor     string
	advanceErr error
	claims     []string
	claimed    map[string]bool
	calls      []string
	applied    []string
	seen       map[string]bool
	status     string
}

func (s *schedulerTestStore) SchedulerCursor(_ context.Context, first string) (string, error) {
	if s.cursor == "" {
		s.cursor = first
	}
	return s.cursor, nil
}

func (s *schedulerTestStore) AdvanceScheduler(_ context.Context, next string) error {
	if s.advanceErr != nil {
		return s.advanceErr
	}
	if next > s.cursor {
		s.cursor = next
	}
	return nil
}

func (s *schedulerTestStore) ClaimNotification(_ context.Context, key string) (bool, error) {
	s.claims = append(s.claims, key)
	if s.claimed == nil {
		s.claimed = make(map[string]bool)
	}
	if s.claimed[key] {
		return false, nil
	}
	s.claimed[key] = true
	return true, nil
}

func (s *schedulerTestStore) record(w core.LessonWindow, event string) error {
	key := w.Start.Format(time.DateOnly) + ":" + event
	s.calls = append(s.calls, key)
	if s.seen == nil {
		s.seen = make(map[string]bool)
	}
	if !s.seen[key] {
		s.seen[key] = true
		s.applied = append(s.applied, key)
	}
	return nil
}

func (s *schedulerTestStore) StartLesson(_ context.Context, w core.LessonWindow) error {
	return s.record(w, "start")
}

func (s *schedulerTestStore) LockLesson(_ context.Context, w core.LessonWindow) error {
	return s.record(w, "lock")
}

func (s *schedulerTestStore) CompleteLesson(_ context.Context, w core.LessonWindow) error {
	return s.record(w, "complete")
}

func (s *schedulerTestStore) GetSchedule(_ context.Context, windows []core.LessonWindow) ([]core.ScheduleEntry, error) {
	status := s.status
	if status == "" {
		status = "scheduled"
	}
	entries := make([]core.ScheduleEntry, len(windows))
	for i, w := range windows {
		entries[i] = core.ScheduleEntry{
			Window: w,
			Lesson: core.Lesson{Date: w.Start.Format(time.DateOnly), Status: status},
		}
	}
	return entries, nil
}

func schedulerTestCalendar() *Calendar {
	day := config.Day{
		Notification: "08:00", AttendanceNotification: "08:30",
		Start: "09:00", Lock: "09:30", End: "10:00",
	}
	return NewCalendar(config.Schedule{
		PlanningWeeks: 1,
		Days:          map[string]config.Day{"monday": day, "wednesday": day},
	}, time.UTC)
}

func TestReconcileReplaysChronologicallyAfterCursorWriteFailure(t *testing.T) {
	ctx := context.Background()
	calendar := schedulerTestCalendar()
	now := time.Date(2025, time.March, 12, 9, 0, 0, 0, time.UTC)
	writeErr := errors.New("cursor write failed")
	store := &schedulerTestStore{cursor: "2025-03-10", advanceErr: writeErr}
	newScheduler := func() *Scheduler {
		return &Scheduler{
			calendar: calendar, service: store, state: store,
			now: func() time.Time { return now },
			notify: func(_ context.Context, w core.LessonWindow, kind string) error {
				t.Fatalf("sent stale notification %s for %v", kind, w.Start)
				return nil
			},
		}
	}
	if err := newScheduler().reconcile(ctx); !errors.Is(err, writeErr) {
		t.Fatalf("first reconcile error = %v, want %v", err, writeErr)
	}
	monday := []string{"2025-03-10:start", "2025-03-10:lock", "2025-03-10:complete"}
	if store.cursor != "2025-03-10" || !slices.Equal(store.applied, monday) {
		t.Fatalf("after write failure: cursor = %q, applied = %v; want Monday cursor and effects %v", store.cursor, store.applied, monday)
	}

	store.advanceErr = nil
	restarted := newScheduler()
	if err := restarted.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	wednesday := []string{"2025-03-12:start", "2025-03-12:lock", "2025-03-12:complete"}
	wantCalls := slices.Concat(monday, monday, wednesday[:1])
	if store.cursor != "2025-03-12" || !slices.Equal(store.calls, wantCalls) {
		t.Fatalf("after restart at Wednesday start: cursor = %q, calls = %v; want Wednesday cursor and calls %v", store.cursor, store.calls, wantCalls)
	}

	now = now.Add(time.Hour)
	if err := restarted.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if err := newScheduler().reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if want := slices.Concat(wantCalls, wednesday); !slices.Equal(store.calls, want) {
		t.Errorf("calls = %v, want %v", store.calls, want)
	}
	if want := slices.Concat(monday, wednesday); !slices.Equal(store.applied, want) {
		t.Errorf("durable effects = %v, want %v", store.applied, want)
	}
	if store.cursor != "2025-03-13" || len(store.claims) != 0 {
		t.Errorf("final cursor = %q, claims = %v; want Thursday cursor and no claims", store.cursor, store.claims)
	}
}

func TestReconcileNotificationFreshnessAndDurableClaims(t *testing.T) {
	const (
		date       = "2025-03-10"
		morning    = "morning_notification"
		attendance = "attendance_notification"
	)
	for _, tt := range []struct {
		name    string
		offset  time.Duration // from the morning notification due time
		status  string
		want    string
		sendErr error
	}{
		{name: "not yet due", offset: -time.Nanosecond},
		{name: "morning just under five minutes old", offset: 5*time.Minute - time.Nanosecond, want: morning},
		{name: "morning at five minutes is stale", offset: 5 * time.Minute},
		{name: "attendance due with failed delivery", offset: 30 * time.Minute, want: attendance, sendErr: errors.New("transport failed")},
		{name: "attendance at five minutes is stale", offset: 35 * time.Minute},
		{name: "cancelled lesson", offset: 30 * time.Minute, status: "cancelled"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calendar := schedulerTestCalendar()
			now := time.Date(2025, time.March, 10, 8, 0, 0, 0, time.UTC).Add(tt.offset)
			store := &schedulerTestStore{status: tt.status}
			var sent []string
			for range 2 {
				s := &Scheduler{
					calendar: calendar, service: store, state: store, logger: slog.Default(),
					now: func() time.Time { return now },
					notify: func(_ context.Context, w core.LessonWindow, kind string) error {
						key := w.Start.Format(time.DateOnly) + ":" + kind
						if !store.claimed[key] {
							t.Errorf("notification %q sent before its durable claim", key)
						}
						sent = append(sent, key)
						return tt.sendErr
					},
				}
				if err := s.reconcile(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			var wantSent, wantClaims []string
			if tt.want != "" {
				key := date + ":" + tt.want
				wantSent = []string{key}
				wantClaims = []string{key, key}
			}
			if !slices.Equal(sent, wantSent) || !slices.Equal(store.claims, wantClaims) {
				t.Errorf("sent = %v, claim attempts = %v; want sent %v and claim attempts %v", sent, store.claims, wantSent, wantClaims)
			}
		})
	}
}
