package core

import (
	"context"
	"strconv"
	"time"
)

func manager(ctx context.Context, tx LessonTx, actor int64) (RosterPerson, error) {
	person, err := tx.Actor(ctx, actor)
	if err != nil {
		return RosterPerson{}, err
	}
	if person.Role != "admin" && (person.Role != "commander" || person.GroupID == 0) {
		return RosterPerson{}, ErrForbidden
	}
	return person, nil
}

func managedMember(ctx context.Context, tx LessonTx, manager RosterPerson, id int64) (RosterPerson, error) {
	member, err := tx.Actor(ctx, id)
	if err != nil {
		return RosterPerson{}, err
	}
	if member.Role != "member" || (manager.Role == "commander" && manager.GroupID != member.GroupID) {
		return RosterPerson{}, ErrForbidden
	}
	return member, nil
}

func beforeLock(l Lesson, w LessonWindow, now time.Time) bool {
	return (l.Status == "scheduled" || l.Status == "in_progress") && now.Before(w.Lock)
}

// AssignManualDuty overrides automatic selection before lock. The member must
// be present and in the queue for their roster group. A commander may assign
// within their own group, but may not replace another group's manual override.
func (s *Service) AssignManualDuty(ctx context.Context, w LessonWindow, actor, member int64) error {
	return s.changeManualDuty(ctx, w, actor, &member)
}

// RemoveManualDuty clears a manual override before lock, within the actor's
// scope. An in-progress lesson immediately returns to automatic selection.
func (s *Service) RemoveManualDuty(ctx context.Context, w LessonWindow, actor int64) error {
	return s.changeManualDuty(ctx, w, actor, nil)
}

func (s *Service) changeManualDuty(ctx context.Context, w LessonWindow, actor int64, member *int64) error {
	date, err := w.date()
	if err != nil {
		return err
	}
	return s.repo.WithLessonTx(ctx, func(tx LessonTx) error {
		person, err := manager(ctx, tx, actor)
		if err != nil {
			return err
		}
		var duty Duty
		if member != nil {
			target, err := managedMember(ctx, tx, person, *member)
			if err != nil {
				return err
			}
			duty = Duty{GroupID: target.GroupID, UserID: *member}
		}
		l, err := tx.Lesson(ctx, date)
		if err != nil {
			return err
		}
		if !beforeLock(l, w, s.now()) {
			return ErrLessonState
		}
		hasManual := l.AssignmentType == "manual" && l.Duty != nil
		if hasManual && person.Role == "commander" && l.Duty.GroupID != person.GroupID {
			return ErrForbidden
		}
		previous := l
		action := "duty.remove_manual"
		if member == nil {
			if !hasManual {
				return nil
			}
			l.Duty, l.AssignmentType = nil, ""
			if l.Status == "in_progress" {
				a, err := tx.Attendance(ctx, date)
				if err != nil {
					return err
				}
				if err := selectAssignment(ctx, tx, &l, a); err != nil {
					return err
				}
			}
		} else {
			a, err := tx.Attendance(ctx, date)
			if err != nil {
				return err
			}
			q, err := tx.Queues(ctx)
			if err != nil {
				return err
			}
			if selected := selectDuty(q, a, &duty); selected == nil || *selected != duty {
				return ErrLessonState
			}
			if hasManual && *l.Duty == duty {
				return nil
			}
			l.Duty, l.AssignmentType = &duty, "manual"
			action = "duty.assign_manual"
		}
		return saveLessonChange(ctx, tx, actor, action, date, previous, l)
	})
}

// CancelLesson lets an admin cancel a scheduled lesson before its start. It
// clears any duty assignment, but does not touch attendance or queue order.
func (s *Service) CancelLesson(ctx context.Context, w LessonWindow, actor int64) error {
	return s.changeLessonStatus(ctx, w, actor, "scheduled", "cancelled", "lesson.cancel")
}

// RestoreLesson lets an admin return a cancelled lesson to scheduled before
// its start. The normal start transition will select a fresh assignment.
func (s *Service) RestoreLesson(ctx context.Context, w LessonWindow, actor int64) error {
	return s.changeLessonStatus(ctx, w, actor, "cancelled", "scheduled", "lesson.restore")
}

func (s *Service) changeLessonStatus(ctx context.Context, w LessonWindow, actor int64, from, to, action string) error {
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
		l, err := tx.Lesson(ctx, date)
		if err != nil {
			return err
		}
		// Do not reopen a lesson whose scheduler events may already be due.
		if !s.now().Before(w.Start) {
			return ErrLessonState
		}
		if l.Status == to {
			return nil
		}
		if l.Status != from {
			return ErrLessonState
		}
		previous := l
		l.Status, l.Duty, l.AssignmentType = to, nil, ""
		return saveLessonChange(ctx, tx, actor, action, date, previous, l)
	})
}

func saveLessonChange(ctx context.Context, tx LessonTx, actor int64, action, date string, before, after Lesson) error {
	if err := tx.SaveLesson(ctx, after); err != nil {
		return err
	}
	return tx.Audit(ctx, strconv.FormatInt(actor, 10), action, date, snapshot(before), snapshot(after))
}
