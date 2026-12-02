package storage

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"dutybot/internal/core"
)

func TestQueueAndHistoryQueries(t *testing.T) {
	ctx := context.Background()
	db := openLifecycleDB(t, ctx, filepath.Join(t.TempDir(), "history.db"))
	seedLifecycleRoster(t, db)
	_, err := db.Exec(`INSERT INTO lessons (id, date, status) VALUES
		(1, '2026-12-01', 'completed'), (2, '2026-12-02', 'completed'), (3, '2026-12-03', 'completed')`)
	mustLifecycleStep(t, "seed lessons", err)
	_, err = db.Exec(`INSERT INTO duty_history (lesson_id, date, group_id, member_id, assignment_type, result, completed_at) VALUES
		(1, '2026-12-01', 1, 23, 'manual', 'completed', '2026-12-01T10:00:00Z'),
		(2, '2026-12-02', 2, 22, 'automatic', 'completed', '2026-12-02T10:00:00Z'),
		(3, '2026-12-03', NULL, NULL, NULL, 'no_duty', '2026-12-03T10:00:00Z')`)
	mustLifecycleStep(t, "seed history", err)
	service := core.NewService(NewLessonRepository(db), nil)
	queues, err := service.GetQueues(ctx, 11)
	want := core.QueueState{{GroupID: 2, Members: []int64{23, 22, 21}}, {GroupID: 1, Members: []int64{11}}}
	if err != nil || !reflect.DeepEqual(queues, want) {
		t.Fatalf("queues = %+v, %v; want %+v", queues, err, want)
	}
	result, err := service.GetHistory(ctx, 11, core.HistoryFilter{})
	if err != nil || result.Completed != 2 || len(result.Entries) != 3 || result.Entries[0].Result != "no_duty" {
		t.Fatalf("history = %+v, %v", result, err)
	}
	// Historical group 1 remains searchable even though member 23 is now in group 2.
	filter := core.HistoryFilter{Date: "2026-12-01", GroupID: 1, MemberID: 23}
	result, err = service.GetHistory(ctx, 11, filter)
	if err != nil || result.Completed != 1 || len(result.Entries) != 1 || result.Entries[0].GroupID != 1 {
		t.Fatalf("filtered history = %+v, %v", result, err)
	}
	filter.GroupID = 2
	result, err = service.GetHistory(ctx, 11, filter)
	if err != nil || result.Completed != 0 || len(result.Entries) != 0 {
		t.Fatalf("non-matching history = %+v, %v", result, err)
	}
}

func TestAuditQueryEnforcesRosterScope(t *testing.T) {
	ctx := context.Background()
	db := openLifecycleDB(t, ctx, filepath.Join(t.TempDir(), "audit.db"))
	seedLifecycleRoster(t, db)
	_, err := db.Exec(`INSERT INTO users (id, full_name, telegram_username, role, group_id, active) VALUES
		(31, 'Commander', 'captain', 'commander', 1, 1), (32, 'Administrator', 'admin', 'admin', NULL, 1),
		(33, 'Inactive', 'retired', 'commander', 1, 0)`)
	mustLifecycleStep(t, "seed managers", err)
	_, err = db.Exec(`INSERT INTO audit_log (actor, action, entity, group_id, previous_state, new_state) VALUES
		('system', 'duty.complete', '2026-12-01', NULL, '{"Duty":{"GroupID":1}}', '{"Duty":{"GroupID":1}}'),
		('32', 'attendance.set', '2026-12-02', 1, NULL, '{"Lesson":{"Duty":{"GroupID":2,"UserID":23}}}'),
		('system', 'duty.lock', '2026-12-03', 1, '{"Duty":{"GroupID":1}}', '{"Duty":{"GroupID":2}}'),
		('system', 'duty.lock', '2026-12-04', NULL, '{"Duty":null}', '{"Duty":{"GroupID":2}}'),
		('11', 'attendance.mark_absent', '2026-12-05', NULL, NULL, '{}'),
		('system', 'duty.lock', '2026-12-06', NULL, 'malformed', '{"Duty":{"GroupID":1}}')`)
	mustLifecycleStep(t, "seed audit events", err)
	service := core.NewService(NewLessonRepository(db), nil)
	for _, actor := range []int64{11, 33, 99} {
		if entries, err := service.GetAudit(ctx, actor); !errors.Is(err, core.ErrForbidden) || len(entries) != 0 {
			t.Fatalf("unauthorized actor %d received %+v, %v", actor, entries, err)
		}
	}
	entries, err := service.GetAudit(ctx, 31)
	if err != nil || len(entries) != 2 || entries[0].Entity != "2026-12-02" || entries[1].Entity != "2026-12-01" {
		t.Fatalf("commander audit = %+v, %v", entries, err)
	}
	for _, entry := range entries {
		if entry.GroupID != 1 || entry.Actor != "" || entry.New != "" || entry.Previous != "" {
			t.Fatalf("commander received sensitive audit fields: %+v", entry)
		}
	}
	entries, err = service.GetAudit(ctx, 32)
	if err != nil || len(entries) != 7 || entries[0].Actor != "system" || entries[0].Previous != "malformed" {
		t.Fatalf("admin audit = %+v, %v", entries, err)
	}
}
