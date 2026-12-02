package core

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

var (
	ErrLessonWindow = errors.New("invalid lesson window")
	ErrTooEarly     = errors.New("lesson event is not due")
	ErrLessonState  = errors.New("lesson operation is not allowed in its current state")
	ErrForbidden    = errors.New("lesson operation is forbidden for this user")
)

// LessonWindow is produced by the configured calendar in the lesson's time zone.
type LessonWindow struct {
	Start, Lock, End time.Time
}

func (w LessonWindow) date() (string, error) {
	if w.Start.IsZero() || !w.Start.Before(w.Lock) || !w.Lock.Before(w.End) {
		return "", ErrLessonWindow
	}
	return w.Start.Format(time.DateOnly), nil
}

type Lesson struct {
	Date           string
	Status         string
	Duty           *Duty
	AssignmentType string
}

type LessonTx interface {
	// Actor returns the active roster entry for id, or ErrForbidden if inactive or missing.
	Actor(ctx context.Context, id int64) (RosterPerson, error)
	Lesson(context.Context, string) (Lesson, error)
	SaveLesson(context.Context, Lesson) error
	Queues(context.Context) (QueueState, error)
	SaveQueues(context.Context, QueueState) error
	Attendance(context.Context, string) (Attendance, error)
	// SaveAttendance accepts "present" as a reset (an explicit row or deletion).
	SaveAttendance(context.Context, string, int64, string) error
	WriteHistory(context.Context, Lesson, time.Time) error
	Audit(context.Context, string, string, string, string, string) error
	MarkEvent(context.Context, string, string) error
}

type LessonRepository interface {
	WithLessonTx(context.Context, func(LessonTx) error) error
}

type Service struct {
	repo LessonRepository
	now  func() time.Time
}

func NewService(repo LessonRepository, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{repo: repo, now: now}
}

func (s *Service) StartLesson(ctx context.Context, w LessonWindow) error {
	return s.transition(ctx, w, "scheduled", "in_progress", "duty.assign_auto", w.Start)
}

func (s *Service) LockLesson(ctx context.Context, w LessonWindow) error {
	return s.transition(ctx, w, "in_progress", "locked", "duty.lock", w.Lock)
}

func (s *Service) CompleteLesson(ctx context.Context, w LessonWindow) error {
	return s.transition(ctx, w, "locked", "completed", "duty.complete", w.End)
}

func (s *Service) transition(ctx context.Context, w LessonWindow, from, to, action string, due time.Time) error {
	date, err := w.date()
	if err != nil {
		return err
	}
	return s.repo.WithLessonTx(ctx, func(tx LessonTx) error {
		l, err := tx.Lesson(ctx, date)
		if err != nil {
			return err
		}
		switch l.Status {
		case "cancelled", "completed":
			return nil
		case "locked":
			if to != "completed" {
				return nil
			}
		case "in_progress":
			if to == "in_progress" {
				return nil
			}
		}
		now := s.now()
		if now.Before(due) {
			return ErrTooEarly
		}
		if l.Status != from {
			return ErrLessonState
		}
		previous := snapshot(l)
		l.Status = to
		if to == "completed" {
			if l.Duty != nil {
				q, err := tx.Queues(ctx)
				if err != nil {
					return err
				}
				// The frozen group consumes its turn even if the member left after lock.
				q.advanceGroupDuty(*l.Duty)
				if err := tx.SaveQueues(ctx, q); err != nil {
					return err
				}
			}
			if err := tx.WriteHistory(ctx, l, now); err != nil {
				return err
			}
		} else {
			a, err := tx.Attendance(ctx, date)
			if err != nil {
				return err
			}
			if to == "locked" {
				for id, status := range a {
					if status == "absent" {
						if err := tx.SaveAttendance(ctx, date, id, "confirmed_absent"); err != nil {
							return err
						}
					}
				}
			}
			if err := selectAssignment(ctx, tx, &l, a); err != nil {
				return err
			}
		}
		if err := tx.SaveLesson(ctx, l); err != nil {
			return err
		}
		if err := tx.Audit(ctx, "system", action, date, previous, snapshot(l)); err != nil {
			return err
		}
		return tx.MarkEvent(ctx, date, action)
	})
}

func selectAssignment(ctx context.Context, tx LessonTx, l *Lesson, a Attendance) error {
	q, err := tx.Queues(ctx)
	if err != nil {
		return err
	}
	applyAssignment(l, q, a)
	return nil
}

func applyAssignment(l *Lesson, q QueueState, a Attendance) {
	var manual *Duty
	if l.AssignmentType == "manual" {
		manual = l.Duty
	}
	l.Duty = selectDuty(q, a, manual)
	switch {
	case l.Duty == nil:
		l.AssignmentType = ""
	case manual != nil && *manual == *l.Duty:
		l.AssignmentType = "manual"
	default:
		l.AssignmentType = "automatic"
	}
}

func snapshot(v any) string {
	data, _ := json.Marshal(v) // All audit snapshots contain only JSON-safe values.
	return string(data)
}
