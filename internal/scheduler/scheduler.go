package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"dutybot/internal/core"
)

const (
	pollInterval       = 5 * time.Second
	notificationMaxAge = 5 * time.Minute
)

type State interface {
	// SchedulerCursor loads the next date, initializing it to first if absent.
	SchedulerCursor(ctx context.Context, first string) (string, error)
	// AdvanceScheduler moves the cursor forward to next without regressing it.
	AdvanceScheduler(ctx context.Context, next string) error
	// ClaimNotification returns true only for the first durable claim of a key.
	ClaimNotification(ctx context.Context, key string) (bool, error)
}

type lessonService interface {
	StartLesson(context.Context, core.LessonWindow) error
	LockLesson(context.Context, core.LessonWindow) error
	CompleteLesson(context.Context, core.LessonWindow) error
	GetSchedule(context.Context, []core.LessonWindow) ([]core.ScheduleEntry, error)
}

type Scheduler struct {
	calendar *Calendar
	service  lessonService
	state    State
	notify   func(context.Context, core.LessonWindow, string) error
	logger   *slog.Logger
	now      func() time.Time
}

func New(calendar *Calendar, service *core.Service, state State, notify func(context.Context, core.LessonWindow, string) error, logger *slog.Logger) *Scheduler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Scheduler{calendar: calendar, service: service, state: state, notify: notify, logger: logger, now: time.Now}
}

// Recover applies due events before an input adapter starts serving requests.
func (s *Scheduler) Recover(ctx context.Context) error {
	return s.reconcile(ctx)
}

// Run reconciles immediately and then polls until cancellation or a durable
// operation fails. A subsequent run resumes from the persisted cursor.
func (s *Scheduler) Run(ctx context.Context) error {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		if err := s.reconcile(ctx); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// reconcile is a single poll, independent of the polling timer.
func (s *Scheduler) reconcile(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	today := s.calendar.localDate(s.now())
	cursor, err := s.state.SchedulerCursor(ctx, today.Format(time.DateOnly))
	if err != nil {
		return fmt.Errorf("load scheduler cursor: %w", err)
	}
	date, err := time.Parse(time.DateOnly, cursor)
	if err != nil {
		return fmt.Errorf("invalid scheduler cursor: %w", err)
	}
	for !date.After(today) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if w, ok := s.calendar.window(date); ok {
			finished, err := s.processLesson(ctx, date, w)
			if err != nil {
				return err
			}
			if !finished {
				return nil
			}
		}
		date = date.AddDate(0, 0, 1)
		next := date.Format(time.DateOnly)
		if err := s.state.AdvanceScheduler(ctx, next); err != nil {
			return fmt.Errorf("advance scheduler cursor to %s: %w", next, err)
		}
	}
	return nil
}

func (s *Scheduler) processLesson(ctx context.Context, date time.Time, w core.LessonWindow) (bool, error) {
	day := s.calendar.days[date.Weekday()]
	morning := s.calendar.wallTime(date, day.Notification)
	attendance := s.calendar.wallTime(date, day.AttendanceNotification)
	dateKey := date.Format(time.DateOnly)
	if !attendance.IsZero() && attendance.Before(w.Start) {
		if err := s.maybeNotify(ctx, w, dateKey, "morning_notification", morning, attendance); err != nil {
			return false, err
		}
		if err := s.maybeNotify(ctx, w, dateKey, "attendance_notification", attendance, w.Start); err != nil {
			return false, err
		}
	}

	// These transitions are idempotent in core. Replay them in order even if
	// a previous run stopped after committing one but before advancing the date.
	for _, event := range []struct {
		name string
		due  time.Time
		run  func(context.Context, core.LessonWindow) error
	}{
		{"start", w.Start, s.service.StartLesson},
		{"lock", w.Lock, s.service.LockLesson},
		{"complete", w.End, s.service.CompleteLesson},
	} {
		if s.now().Before(event.due) {
			return false, nil
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if err := event.run(ctx, w); err != nil {
			if errors.Is(err, core.ErrTooEarly) {
				return false, nil
			}
			return false, fmt.Errorf("%s lesson %s: %w", event.name, dateKey, err)
		}
	}
	return true, nil
}

func (s *Scheduler) maybeNotify(ctx context.Context, w core.LessonWindow, date, kind string, due, cutoff time.Time) error {
	eligible := func() bool {
		now := s.now()
		return !now.Before(due) && now.Before(cutoff) && now.Sub(due) < notificationMaxAge
	}
	if s.notify == nil || due.IsZero() || !eligible() {
		return nil
	}
	entries, err := s.service.GetSchedule(ctx, []core.LessonWindow{w})
	if err != nil {
		return fmt.Errorf("read lesson %s for %s: %w", date, kind, err)
	}
	if len(entries) == 0 || entries[0].Lesson.Status != "scheduled" || !eligible() {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	claimed, err := s.state.ClaimNotification(ctx, date+":"+kind)
	if err != nil {
		return fmt.Errorf("claim %s for %s: %w", kind, date, err)
	}
	if claimed && ctx.Err() == nil && eligible() {
		if err := s.notify(ctx, w, kind); err != nil {
			// Transport errors can contain credentials or message contents.
			s.logger.WarnContext(ctx, "scheduler notification failed", "date", date, "kind", kind, "error_type", fmt.Sprintf("%T", err))
		}
	}
	return nil
}
