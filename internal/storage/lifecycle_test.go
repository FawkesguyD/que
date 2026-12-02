package storage

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dutybot/internal/core"
)

func TestLessonLifecyclePersistsAssignmentAndQueues(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "lifecycle.db")
	db := openLifecycleDB(t, ctx, path)
	seedLifecycleRoster(t, db)
	w := lifecycleWindow()
	date := w.Start.Format(time.DateOnly)
	now := w.Start.Add(-time.Minute)
	clock := func() time.Time { return now }
	service := core.NewService(NewLessonRepository(db), clock)

	mustLifecycleStep(t, "mark absent", service.MarkAbsent(ctx, w, 23))
	checkLifecycleLesson(t, db, date, "scheduled", nil, nil, nil)
	checkLifecycleAttendance(t, db, date, 23, "absent")
	next := core.LessonWindow{Start: w.Start.AddDate(0, 0, 3), Lock: w.Lock.AddDate(0, 0, 3), End: w.End.AddDate(0, 0, 3)}
	forecast, err := service.GetSchedule(ctx, []core.LessonWindow{w, next})
	mustLifecycleStep(t, "forecast", err)
	if got := forecast[0].Lesson.Duty; got == nil || *got != (core.Duty{GroupID: 2, UserID: 22}) {
		t.Fatalf("current forecast = %+v, want group 2 member 22", got)
	}
	if got := forecast[1].Lesson.Duty; got == nil || *got != (core.Duty{GroupID: 1, UserID: 11}) {
		t.Fatalf("next forecast = %+v, want group 1 member 11", got)
	}
	checkInt(t, db, `SELECT count(*) FROM lessons`, 1)

	now = w.Start
	mustLifecycleStep(t, "start", service.StartLesson(ctx, w))
	checkLifecycleLesson(t, db, date, "in_progress", 2, 22, "automatic")
	checkLifecycleAttendance(t, db, date, 23, "absent")
	checkLifecycleQueues(t, db, []int{2, 1}, []int{23, 22, 21})

	now = w.Lock
	if err := service.MarkAbsent(ctx, w, 22); !errors.Is(err, core.ErrLessonState) {
		t.Fatalf("assignment changed across overdue lock: %v", err)
	}
	mustLifecycleStep(t, "lock", service.LockLesson(ctx, w))
	checkLifecycleLesson(t, db, date, "locked", 2, 22, "automatic")
	checkLifecycleAttendance(t, db, date, 23, "confirmed_absent")
	checkLifecycleQueues(t, db, []int{2, 1}, []int{23, 22, 21})
	checkInt(t, db, `SELECT count(*) FROM duty_history`, 0)

	now = w.End
	mustLifecycleStep(t, "complete", service.CompleteLesson(ctx, w))
	mustLifecycleStep(t, "close database", db.Close())
	db = openLifecycleDB(t, ctx, path)
	service = core.NewService(NewLessonRepository(db), clock)

	// Verify the completed state survived reopening, before retrying anything.
	checkCompleted := func() {
		t.Helper()
		checkInt(t, db, `SELECT count(*) FROM lessons`, 1)
		checkLifecycleLesson(t, db, date, "completed", 2, 22, "automatic")
		checkLifecycleAttendance(t, db, date, 23, "confirmed_absent")
		checkInt(t, db, `SELECT count(*) FROM attendance`, 1)
		// Group 2 and member 22 consumed their turns; absent member 23 kept first priority.
		checkLifecycleQueues(t, db, []int{1, 2}, []int{23, 21, 22})
		checkLifecycleHistory(t, db, date, "completed", w.End, 2, 22, "automatic")
		checkLifecycleRow(t, db, `SELECT count(*) FROM audit_log
			WHERE entity = ? AND actor = '23' AND action = 'attendance.mark_absent'`, date)
		for _, action := range []string{"duty.assign_auto", "duty.lock", "duty.complete"} {
			checkLifecycleRow(t, db, `SELECT count(*) FROM audit_log
				WHERE entity = ? AND actor = 'system' AND action = ?`, date, action)
			checkLifecycleRow(t, db, `SELECT count(*) FROM scheduler_events WHERE event_key = ?`, date+":"+action)
		}
		checkInt(t, db, `SELECT count(*) FROM audit_log WHERE entity <> 'roster'`, 4)
		checkInt(t, db, `SELECT count(*) FROM scheduler_events`, 3)
	}
	checkCompleted()

	now = w.End.Add(time.Minute)
	mustLifecycleStep(t, "retry start", service.StartLesson(ctx, w))
	mustLifecycleStep(t, "retry lock", service.LockLesson(ctx, w))
	mustLifecycleStep(t, "retry complete", service.CompleteLesson(ctx, w))
	checkCompleted()
}

func TestLessonLifecyclePersistsNoDutyHistory(t *testing.T) {
	ctx := context.Background()
	db := openLifecycleDB(t, ctx, filepath.Join(t.TempDir(), "no-duty.db"))
	seedLifecycleRoster(t, db)
	w := lifecycleWindow()
	date := w.Start.Format(time.DateOnly)
	now := w.Start.Add(-time.Minute)
	service := core.NewService(NewLessonRepository(db), func() time.Time { return now })
	for _, member := range []int64{23, 22, 21, 11} {
		mustLifecycleStep(t, "mark absent", service.MarkAbsent(ctx, w, member))
	}

	now = w.Start
	mustLifecycleStep(t, "start", service.StartLesson(ctx, w))
	checkLifecycleLesson(t, db, date, "in_progress", nil, nil, nil)
	now = w.Lock
	mustLifecycleStep(t, "lock", service.LockLesson(ctx, w))
	checkLifecycleLesson(t, db, date, "locked", nil, nil, nil)
	now = w.End
	mustLifecycleStep(t, "complete", service.CompleteLesson(ctx, w))

	checkLifecycleLesson(t, db, date, "completed", nil, nil, nil)
	checkLifecycleHistory(t, db, date, "no_duty", w.End, nil, nil, nil)
	checkLifecycleQueues(t, db, []int{2, 1}, []int{23, 22, 21})
}

func TestLessonLifecycleRollsBackFailedCompletion(t *testing.T) {
	ctx := context.Background()
	db := openLifecycleDB(t, ctx, filepath.Join(t.TempDir(), "rollback.db"))
	seedLifecycleRoster(t, db)
	w := lifecycleWindow()
	date := w.Start.Format(time.DateOnly)
	now := w.Start
	service := core.NewService(NewLessonRepository(db), func() time.Time { return now })
	mustLifecycleStep(t, "start", service.StartLesson(ctx, w))
	now = w.Lock
	mustLifecycleStep(t, "lock", service.LockLesson(ctx, w))

	// Fail the last write, after the queue, history, lesson and audit writes.
	_, err := db.Exec(`CREATE TRIGGER fail_completion_event BEFORE INSERT ON scheduler_events
		WHEN NEW.event_key LIKE '%:duty.complete'
		BEGIN SELECT RAISE(ABORT, 'test completion failure'); END`)
	mustLifecycleStep(t, "create failure trigger", err)
	now = w.End
	if err := service.CompleteLesson(ctx, w); err == nil || !strings.Contains(err.Error(), "test completion failure") {
		t.Fatalf("complete with trigger: got %v, want injected failure", err)
	}

	checkLifecycleLesson(t, db, date, "locked", 2, 23, "automatic")
	checkLifecycleQueues(t, db, []int{2, 1}, []int{23, 22, 21})
	checkInt(t, db, `SELECT count(*) FROM duty_history`, 0)
	checkInt(t, db, `SELECT count(*) FROM audit_log WHERE action = 'duty.complete'`, 0)
	checkInt(t, db, `SELECT count(*) FROM scheduler_events`, 2)

	_, err = db.Exec(`DROP TRIGGER fail_completion_event`)
	mustLifecycleStep(t, "drop failure trigger", err)
	mustLifecycleStep(t, "retry complete", service.CompleteLesson(ctx, w))
	checkLifecycleLesson(t, db, date, "completed", 2, 23, "automatic")
	checkLifecycleQueues(t, db, []int{1, 2}, []int{22, 21, 23})
	checkLifecycleHistory(t, db, date, "completed", w.End, 2, 23, "automatic")
	checkLifecycleRow(t, db, `SELECT count(*) FROM scheduler_events WHERE event_key = ?`, date+":duty.complete")
}

func openLifecycleDB(t *testing.T, ctx context.Context, path string) *sql.DB {
	t.Helper()
	db, err := Open(ctx, path)
	mustLifecycleStep(t, "open database", err)
	t.Cleanup(func() { db.Close() })
	return db
}

func seedLifecycleRoster(t *testing.T, db *sql.DB) {
	t.Helper()
	// Queue order deliberately differs from ID order.
	mustSyncRoster(t, db, core.Roster{
		Groups: []int64{2, 1},
		People: []core.RosterPerson{
			{ID: 23, Name: "Alice", Username: "alice", Role: "member", GroupID: 2},
			{ID: 22, Name: "Bob", Username: "bob", Role: "member", GroupID: 2},
			{ID: 21, Name: "Carol", Username: "carol", Role: "member", GroupID: 2},
			{ID: 11, Name: "Dana", Username: "dana", Role: "member", GroupID: 1},
		},
	})
}

func lifecycleWindow() core.LessonWindow {
	start := time.Date(2026, 12, 2, 0, 30, 0, 0, time.FixedZone("lesson", 3*60*60))
	return core.LessonWindow{Start: start, Lock: start.Add(15 * time.Minute), End: start.Add(time.Hour)}
}

func mustLifecycleStep(t *testing.T, step string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", step, err)
	}
}

func checkLifecycleLesson(t *testing.T, db *sql.DB, date, status string, group, member, assignment any) {
	t.Helper()
	checkLifecycleRow(t, db, `SELECT count(*) FROM lessons WHERE date = ? AND status = ?
		AND assigned_group_id IS ? AND assigned_member_id IS ? AND assignment_type IS ?`, date, status, group, member, assignment)
}

func checkLifecycleAttendance(t *testing.T, db *sql.DB, date string, member int, status string) {
	t.Helper()
	checkLifecycleRow(t, db, `SELECT count(*) FROM attendance JOIN lessons ON lessons.id = attendance.lesson_id
		WHERE lessons.date = ? AND attendance.member_id = ? AND attendance.status = ?`, date, member, status)
}

func checkLifecycleQueues(t *testing.T, db *sql.DB, groups, groupTwo []int) {
	t.Helper()
	for i, group := range groups {
		checkLifecycleRow(t, db, `SELECT count(*) FROM groups WHERE id = ? AND queue_position = ?`, group, i+1)
	}
	for i, member := range groupTwo {
		checkLifecycleRow(t, db, `SELECT count(*) FROM users WHERE group_id = 2 AND id = ? AND queue_position = ?`, member, i+1)
	}
	checkLifecycleRow(t, db, `SELECT count(*) FROM users WHERE group_id = 1 AND id = 11 AND queue_position = 1`)
}

func checkLifecycleHistory(t *testing.T, db *sql.DB, date, result string, completedAt time.Time, group, member, assignment any) {
	t.Helper()
	checkInt(t, db, `SELECT count(*) FROM duty_history`, 1)
	checkLifecycleRow(t, db, `SELECT count(*) FROM duty_history AS h JOIN lessons AS l ON l.id = h.lesson_id
		WHERE l.date = ? AND h.date = l.date AND h.result = ? AND h.completed_at = ?
		AND h.group_id IS ? AND h.member_id IS ? AND h.assignment_type IS ?`,
		date, result, completedAt.UTC().Format(time.RFC3339Nano), group, member, assignment)
}

func checkLifecycleRow(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	var got int
	if err := db.QueryRow(query, args...).Scan(&got); err != nil {
		t.Fatalf("%s (%v): %v", query, args, err)
	}
	if got != 1 {
		t.Errorf("%s (%v): got %d matching rows, want 1", query, args, got)
	}
}
