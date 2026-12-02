package core

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

type operationTx struct {
	LessonTx // Unexpected repository calls fail the test.
	lesson   Lesson
	rows     Attendance
	actions  []string
}

func (tx *operationTx) WithLessonTx(_ context.Context, fn func(LessonTx) error) error {
	return fn(tx)
}

func (tx *operationTx) Actor(_ context.Context, id int64) (RosterPerson, error) {
	switch id {
	case 1:
		return RosterPerson{ID: id, Role: "admin"}, nil
	case 2:
		return RosterPerson{ID: id, Role: "commander", GroupID: 2}, nil
	case 11, 21:
		return RosterPerson{ID: id, Role: "member", GroupID: id / 10}, nil
	default:
		return RosterPerson{}, ErrForbidden
	}
}

func (tx *operationTx) Lesson(context.Context, string) (Lesson, error) { return tx.lesson, nil }
func (tx *operationTx) SaveLesson(_ context.Context, lesson Lesson) error {
	tx.lesson = lesson
	return nil
}

func (tx *operationTx) Queues(context.Context) (QueueState, error) { return sampleQueues(), nil }
func (tx *operationTx) Attendance(context.Context, string) (Attendance, error) {
	return tx.rows, nil
}

func (tx *operationTx) SaveAttendance(_ context.Context, _ string, id int64, status string) error {
	tx.rows[id] = status
	return nil
}

func (tx *operationTx) Audit(_ context.Context, _, action, _, _, _ string) error {
	tx.actions = append(tx.actions, action)
	return nil
}

func operationWindow() LessonWindow {
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	return LessonWindow{Start: start, Lock: start.Add(time.Hour), End: start.Add(2 * time.Hour)}
}

func TestCancelOwnAbsenceReevaluatesDuty(t *testing.T) {
	ctx, w := context.Background(), operationWindow()
	tx := &operationTx{
		lesson: Lesson{Status: "in_progress", Duty: &Duty{2, 21}, AssignmentType: "automatic"},
		rows:   Attendance{11: "absent", 21: "forced_present"},
	}
	s := NewService(tx, func() time.Time { return w.Start })
	if err := s.CancelAbsence(ctx, w, 11); err != nil {
		t.Fatal(err)
	}
	if tx.rows[11] != "present" || tx.lesson.Duty == nil || *tx.lesson.Duty != (Duty{1, 11}) {
		t.Fatalf("cancellation did not restore attendance and duty: %v, %+v", tx.rows, tx.lesson)
	}
	if err := s.CancelAbsence(ctx, w, 11); err != nil || len(tx.actions) != 1 {
		t.Fatalf("cancellation was not idempotent: %v, %v", err, tx.actions)
	}
	if err := s.CancelAbsence(ctx, w, 21); !errors.Is(err, ErrForbidden) {
		t.Fatalf("forced attendance: got %v, want ErrForbidden", err)
	}
	tx.rows[21] = "confirmed_absent"
	if err := s.CancelAbsence(ctx, w, 21); err != nil || tx.rows[21] != "present" {
		t.Fatalf("confirmed absence was not cancelled: %v, %v", err, tx.rows)
	}
}

func TestFirstPresenceConfirmationIsStored(t *testing.T) {
	ctx, w := context.Background(), operationWindow()
	tx := &operationTx{lesson: Lesson{Status: "scheduled"}, rows: Attendance{}}
	s := NewService(tx, func() time.Time { return w.Start })
	for i := 0; i < 2; i++ {
		if err := s.CancelAbsence(ctx, w, 11); err != nil {
			t.Fatal(err)
		}
	}
	if tx.rows[11] != "present" || len(tx.actions) != 1 {
		t.Fatalf("expected one explicit confirmation: %v, %v", tx.rows, tx.actions)
	}
}

func TestAttendanceScopeAndSnapshot(t *testing.T) {
	ctx, w := context.Background(), operationWindow()
	tx := &operationTx{lesson: Lesson{Status: "scheduled"}, rows: Attendance{11: "absent", 21: "absent"}}
	s := NewService(tx, func() time.Time { return w.Start })
	scoped, err := s.ScopedAttendanceForLesson(ctx, w, 2)
	if err != nil || !reflect.DeepEqual(scoped, Attendance{21: "absent"}) {
		t.Fatalf("commander snapshot: %v, %v", scoped, err)
	}
	all, err := s.AttendanceForLesson(ctx, w)
	if err != nil || !reflect.DeepEqual(all, tx.rows) {
		t.Fatalf("trusted snapshot: %v, %v", all, err)
	}
	delete(all, 11)
	if tx.rows[11] != "absent" {
		t.Fatal("trusted snapshot aliases repository data")
	}
	if err := s.SetAttendance(ctx, w, 2, 11, "forced_present"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("cross-group edit: got %v, want ErrForbidden", err)
	}
	if err := s.SetAttendance(ctx, w, 2, 21, "forced_present"); err != nil || tx.rows[21] != "forced_present" {
		t.Fatalf("own-group edit not recorded: %v, %v", tx.rows, err)
	}
	if _, err := s.ScopedAttendanceForLesson(ctx, w, 99); !errors.Is(err, ErrForbidden) {
		t.Fatalf("missing actor: got %v, want ErrForbidden", err)
	}
}

func TestManualDutyAndCancellationLimits(t *testing.T) {
	ctx, w := context.Background(), operationWindow()
	tx := &operationTx{lesson: Lesson{Status: "scheduled"}, rows: Attendance{21: "present"}}
	now := w.Start.Add(-time.Minute)
	s := NewService(tx, func() time.Time { return now })
	if err := s.AssignManualDuty(ctx, w, 2, 21); err != nil || tx.lesson.AssignmentType != "manual" {
		t.Fatalf("manual assignment not recorded: %+v, %v", tx.lesson, err)
	}
	if err := s.CancelLesson(ctx, w, 2); !errors.Is(err, ErrForbidden) {
		t.Fatalf("commander cancellation: got %v, want ErrForbidden", err)
	}
	if err := s.CancelLesson(ctx, w, 1); err != nil || tx.lesson.Status != "cancelled" || tx.lesson.Duty != nil {
		t.Fatalf("admin cancellation: %+v, %v", tx.lesson, err)
	}
	if err := s.RestoreLesson(ctx, w, 1); err != nil || tx.lesson.Status != "scheduled" || tx.rows[21] != "present" {
		t.Fatalf("restoration: %+v, %v, %v", tx.lesson, tx.rows, err)
	}
	tx.lesson.Status, now = "in_progress", w.Start
	if err := s.AssignManualDuty(ctx, w, 2, 21); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveManualDuty(ctx, w, 1); err != nil || tx.lesson.AssignmentType != "automatic" || tx.lesson.Duty == nil || *tx.lesson.Duty != (Duty{1, 11}) {
		t.Fatalf("manual removal did not select automatic duty: %+v, %v", tx.lesson, err)
	}
	now = w.Lock
	if err := s.AssignManualDuty(ctx, w, 2, 21); !errors.Is(err, ErrLessonState) {
		t.Fatalf("assignment at lock: got %v, want ErrLessonState", err)
	}
}
