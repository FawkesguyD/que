package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"dutybot/internal/core"
)

func TestSyncRosterPreservesQueuesAndTelegramBindingOnRename(t *testing.T) {
	db := openRosterTestDB(t)
	roster := core.Roster{
		Groups: []int64{1, 2},
		People: []core.RosterPerson{
			{ID: 11, Name: "Alice", Username: "alice", Role: "member", GroupID: 1},
			{ID: 12, Name: "Bob", Username: "bob", Role: "member", GroupID: 1},
		},
	}
	mustSyncRoster(t, db, roster)

	// Simulate queue rotations after the initial sync.
	execRosterTestSQL(t, db, `UPDATE groups SET queue_position = 3 WHERE id = 1;
		UPDATE users SET queue_position = 3, telegram_id = 123456 WHERE id = 11`)
	roster.People[0].Name = "Alice Rivera"
	roster.People[0].Username = "alice_rivera"
	mustSyncRoster(t, db, roster)

	checkInt(t, db, `SELECT queue_position FROM groups WHERE id = 1`, 3)
	checkInt(t, db, `SELECT queue_position FROM groups WHERE id = 2`, 2)
	checkInt(t, db, `SELECT queue_position FROM users WHERE id = 11`, 3)
	checkInt(t, db, `SELECT queue_position FROM users WHERE id = 12`, 2)
	checkInt(t, db, `SELECT count(*) FROM users
		WHERE id = 11 AND full_name = 'Alice Rivera' AND telegram_username = 'alice_rivera'
			AND telegram_id = 123456 AND active = 1`, 1)
}

func TestSyncRosterRoleTransferAndRemovalRetainsHistory(t *testing.T) {
	db := openRosterTestDB(t)
	roster := core.Roster{
		Groups: []int64{1, 2},
		People: []core.RosterPerson{
			{ID: 11, Name: "Alice", Username: "alice", Role: "member", GroupID: 1},
			{ID: 12, Name: "Bob", Username: "bob", Role: "member", GroupID: 1},
			{ID: 13, Name: "Carol", Username: "carol", Role: "commander", GroupID: 1},
			{ID: 21, Name: "Dana", Username: "dana", Role: "member", GroupID: 2},
			{ID: 22, Name: "Evan", Username: "evan", Role: "member", GroupID: 2},
		},
	}
	mustSyncRoster(t, db, roster)
	execRosterTestSQL(t, db, `UPDATE users SET queue_position = 8 WHERE id = 21;
		INSERT INTO lessons(id, date, status, assigned_member_id, assignment_type)
			VALUES (1, '2026-01-01', 'completed', 22, 'automatic');
		INSERT INTO attendance(lesson_id, member_id, status) VALUES (1, 22, 'present');
		INSERT INTO duty_history(lesson_id, date, group_id, member_id, assignment_type, result, completed_at)
			VALUES (1, '2026-01-01', 2, 22, 'automatic', 'completed', '2026-01-01T10:00:00Z')`)

	roster.People[0].Role = "commander"
	roster.People[1].GroupID = 2
	roster.People[2].Role = "member"
	roster.People = roster.People[:4]
	mustSyncRoster(t, db, roster)

	checkInt(t, db, `SELECT count(*) FROM users
		WHERE id = 11 AND role = 'commander' AND group_id = 1 AND queue_position IS NULL AND active = 1`, 1)
	checkInt(t, db, `SELECT count(*) FROM users
		WHERE id = 12 AND role = 'member' AND group_id = 2 AND queue_position = 9 AND active = 1`, 1)
	checkInt(t, db, `SELECT count(*) FROM users
		WHERE id = 13 AND role = 'member' AND group_id = 1 AND queue_position = 1 AND active = 1`, 1)
	checkInt(t, db, `SELECT queue_position FROM users WHERE id = 21`, 8)
	checkInt(t, db, `SELECT count(*) FROM users
		WHERE id = 22 AND group_id = 2 AND queue_position IS NULL AND active = 0`, 1)
	checkInt(t, db, `SELECT count(*) FROM lessons WHERE id = 1 AND assigned_member_id = 22 AND status = 'completed'`, 1)
	checkInt(t, db, `SELECT count(*) FROM attendance WHERE lesson_id = 1 AND member_id = 22 AND status = 'present'`, 1)
	checkInt(t, db, `SELECT count(*) FROM duty_history
		WHERE lesson_id = 1 AND group_id = 2 AND member_id = 22 AND result = 'completed'`, 1)
}

func TestSyncRosterRollsBackOnArchivedNicknameCollision(t *testing.T) {
	db := openRosterTestDB(t)
	roster := core.Roster{
		Groups: []int64{1},
		People: []core.RosterPerson{
			{ID: 11, Name: "Alice", Username: "alice", Role: "member", GroupID: 1},
			{ID: 12, Name: "Bob", Username: "bob", Role: "member", GroupID: 1},
		},
	}
	mustSyncRoster(t, db, roster)
	roster.People = roster.People[:1]
	mustSyncRoster(t, db, roster)
	checkInt(t, db, `SELECT active FROM users WHERE id = 12`, 0)

	// The new group and the first person's rename precede the collision.
	roster.Groups = append(roster.Groups, 2)
	roster.People[0].Name = "Alice Rivera"
	roster.People = append(roster.People, core.RosterPerson{
		ID: 21, Name: "Robert", Username: "BOB", Role: "member", GroupID: 2,
	})
	err := SyncRoster(context.Background(), db, roster)
	if err == nil || !strings.Contains(err.Error(), "UNIQUE constraint failed: users.telegram_username") {
		t.Fatalf("expected unique nickname constraint error, got %v", err)
	}

	checkInt(t, db, `SELECT count(*) FROM groups WHERE id = 2`, 0)
	checkInt(t, db, `SELECT count(*) FROM users WHERE id = 11 AND full_name = 'Alice' AND active = 1 AND queue_position = 1`, 1)
	checkInt(t, db, `SELECT count(*) FROM users WHERE id = 12 AND telegram_username = 'bob' AND active = 0 AND queue_position IS NULL`, 1)
	checkInt(t, db, `SELECT count(*) FROM users WHERE id = 21`, 0)
	checkInt(t, db, `SELECT count(*) FROM audit_log WHERE action = 'config.sync'`, 2)
}

func TestSyncRosterIsIdempotent(t *testing.T) {
	db := openRosterTestDB(t)
	roster := core.Roster{
		Groups: []int64{1},
		People: []core.RosterPerson{
			{ID: 1, Name: "Admin", Username: "admin", Role: "admin"},
			{ID: 11, Name: "Alice", Username: "alice", Role: "member", GroupID: 1},
		},
	}
	mustSyncRoster(t, db, roster)
	checkInt(t, db, `SELECT count(*) FROM audit_log WHERE action = 'config.sync'`, 1)
	var changes int
	if err := db.QueryRow(`SELECT total_changes()`).Scan(&changes); err != nil {
		t.Fatal(err)
	}

	mustSyncRoster(t, db, roster)
	checkInt(t, db, `SELECT total_changes()`, changes)
	checkInt(t, db, `SELECT count(*) FROM audit_log WHERE action = 'config.sync'`, 1)
}

func openRosterTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := Open(context.Background(), filepath.Join(t.TempDir(), "roster.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func mustSyncRoster(t *testing.T, db *sql.DB, roster core.Roster) {
	t.Helper()
	if err := SyncRoster(context.Background(), db, roster); err != nil {
		t.Fatalf("sync roster: %v", err)
	}
}

func execRosterTestSQL(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	if _, err := db.Exec(query); err != nil {
		t.Fatalf("seed roster test: %v", err)
	}
}
