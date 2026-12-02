package core

import (
	"context"
	"errors"
	"maps"
	"strconv"
)

var ErrAttendanceStatus = errors.New("invalid attendance status")
var ErrDutyChanged = errors.New("displayed duty no longer matches current assignment")

// SkipDuty records the displayed assignee's absence and selects a replacement
// in the same transaction. The member keeps their place in the duty queue.
func (s *Service) SkipDuty(ctx context.Context, w LessonWindow, actor, expected int64) error {
	date, err := w.date()
	if err != nil {
		return err
	}
	return s.repo.WithLessonTx(ctx, func(tx LessonTx) error {
		person, err := tx.Actor(ctx, actor)
		if err != nil {
			return err
		}
		if person.Role != "admin" {
			return ErrForbidden
		}
		lesson, err := tx.Lesson(ctx, date)
		if err != nil {
			return err
		}
		if !beforeLock(lesson, w, s.now()) {
			return ErrLessonState
		}
		q, err := tx.Queues(ctx)
		if err != nil {
			return err
		}
		a, err := tx.Attendance(ctx, date)
		if err != nil {
			return err
		}
		applyAssignment(&lesson, q, a)
		if lesson.Duty == nil || lesson.Duty.UserID != expected {
			return ErrDutyChanged
		}
		before := attendanceChange{expected, a[expected], lesson}
		next := make(Attendance, len(a)+1)
		maps.Copy(next, a)
		next[expected] = "absent"
		applyAssignment(&lesson, q, next)
		if err := tx.SaveLesson(ctx, lesson); err != nil {
			return err
		}
		if err := tx.SaveAttendance(ctx, date, expected, "absent"); err != nil {
			return err
		}
		return tx.Audit(ctx, strconv.FormatInt(actor, 10), "attendance.set", date,
			snapshot(before), snapshot(attendanceChange{expected, "absent", lesson}))
	})
}

// AttendanceForLesson returns a detached, unfiltered snapshot for trusted
// notification code. Missing rows mean present, even for an unsaved lesson.
func (s *Service) AttendanceForLesson(ctx context.Context, w LessonWindow) (Attendance, error) {
	return s.lessonAttendance(ctx, w, nil)
}

// ScopedAttendanceForLesson returns all rows to an admin and only rows for
// current member-role users in the commander's group to a commander.
func (s *Service) ScopedAttendanceForLesson(ctx context.Context, w LessonWindow, actor int64) (Attendance, error) {
	return s.lessonAttendance(ctx, w, &actor)
}

func (s *Service) lessonAttendance(ctx context.Context, w LessonWindow, actor *int64) (Attendance, error) {
	date, err := w.date()
	if err != nil {
		return nil, err
	}
	var result Attendance
	err = s.repo.WithLessonTx(ctx, func(tx LessonTx) error {
		var commanderGroup int64
		if actor != nil {
			person, err := manager(ctx, tx, *actor)
			if err != nil {
				return err
			}
			if person.Role == "commander" {
				commanderGroup = person.GroupID
			}
		}
		a, err := tx.Attendance(ctx, date)
		if err != nil {
			return err
		}
		if commanderGroup == 0 {
			result = maps.Clone(a)
			return nil
		}
		q, err := tx.Queues(ctx)
		if err != nil {
			return err
		}
		result = make(Attendance)
		for _, group := range q {
			if group.GroupID == commanderGroup {
				for _, id := range group.Members {
					if status, ok := a[id]; ok {
						result[id] = status
					}
				}
				break
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// MarkAbsent records a member's own absence. The caller resolves the actor ID
// and selects the current or next calendar lesson before calling this method.
func (s *Service) MarkAbsent(ctx context.Context, w LessonWindow, actor int64) error {
	return s.changeAttendance(ctx, w, actor, actor, "absent", "attendance.mark_absent", true)
}

// CancelAbsence confirms presence and withdraws any absence, including a confirmed one.
// It cannot override forced presence.
func (s *Service) CancelAbsence(ctx context.Context, w LessonWindow, actor int64) error {
	return s.changeAttendance(ctx, w, actor, actor, "present", "attendance.cancel_absence", true)
}

// SetAttendance lets an admin edit any active member, or a commander edit a
// member of their own group, before lock. Present records an explicit confirmation.
func (s *Service) SetAttendance(ctx context.Context, w LessonWindow, actor, member int64, status string) error {
	switch status {
	case "present", "absent", "confirmed_absent", "forced_present":
	default:
		return ErrAttendanceStatus
	}
	return s.changeAttendance(ctx, w, actor, member, status, "attendance.set", false)
}

func (s *Service) changeAttendance(ctx context.Context, w LessonWindow, actor, member int64, status, action string, self bool) error {
	date, err := w.date()
	if err != nil {
		return err
	}
	return s.repo.WithLessonTx(ctx, func(tx LessonTx) error {
		if self {
			person, err := tx.Actor(ctx, actor)
			if err != nil {
				return err
			}
			if person.Role != "member" {
				return ErrForbidden
			}
		} else {
			person, err := manager(ctx, tx, actor)
			if err != nil {
				return err
			}
			if _, err := managedMember(ctx, tx, person, member); err != nil {
				return err
			}
		}
		l, err := tx.Lesson(ctx, date)
		if err != nil {
			return err
		}
		now := s.now()
		if self && l.Status == "locked" {
			// The frozen assignee cannot change their own attendance.
			if !now.Before(w.End) || (l.Duty != nil && l.Duty.UserID == actor) {
				return ErrLessonState
			}
		} else if !beforeLock(l, w, now) {
			return ErrLessonState
		}
		if self {
			q, err := tx.Queues(ctx)
			if err != nil {
				return err
			}
			if !selectDutyForMember(q, actor) {
				return ErrForbidden
			}
		}
		a, err := tx.Attendance(ctx, date)
		if err != nil {
			return err
		}
		previous := a[member]
		if self {
			switch previous {
			case "forced_present":
				return ErrForbidden
			case "confirmed_absent":
				if status == "absent" {
					return nil
				}
			}
		}
		if previous == status {
			return nil
		}
		oldLesson := l
		if l.Status == "in_progress" {
			next := make(Attendance, len(a)+1)
			maps.Copy(next, a)
			next[member] = status
			if err := selectAssignment(ctx, tx, &l, next); err != nil {
				return err
			}
		}
		if err := tx.SaveLesson(ctx, l); err != nil {
			return err
		}
		if err := tx.SaveAttendance(ctx, date, member, status); err != nil {
			return err
		}
		auditMember := member
		if self {
			auditMember = 0 // The audit actor already identifies the member.
		}
		return tx.Audit(ctx, strconv.FormatInt(actor, 10), action, date,
			snapshot(attendanceChange{auditMember, previous, oldLesson}), snapshot(attendanceChange{auditMember, status, l}))
	})
}

type attendanceChange struct {
	MemberID   int64 `json:",omitempty"`
	Attendance string
	Lesson     Lesson
}
