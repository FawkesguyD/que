package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestOpenReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "duty #1.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("INSERT INTO groups(id, queue_position) VALUES (7, 3)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	checkInt(t, db, "PRAGMA user_version", 4)
	checkInt(t, db, "SELECT queue_position FROM groups WHERE id = 7", 3)
}

func TestOpenRollsBackFailedMigration(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "duty.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec("CREATE TABLE lessons (marker INTEGER); INSERT INTO lessons VALUES (42)"); err != nil {
		t.Fatal(err)
	}
	if db, err := Open(ctx, path); err == nil {
		db.Close()
		t.Fatal("expected migration to fail on existing lessons table")
	}
	checkInt(t, raw, "PRAGMA user_version", 0)
	checkInt(t, raw, "SELECT count(*) FROM sqlite_schema WHERE name IN ('groups', 'users')", 0)
	checkInt(t, raw, "SELECT marker FROM lessons", 42)
	if _, err := raw.Exec("ALTER TABLE lessons RENAME TO legacy_lessons"); err != nil {
		t.Fatal(err)
	}
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	checkInt(t, db, "PRAGMA user_version", 4)
	checkInt(t, db, "SELECT marker FROM legacy_lessons", 42)
}

func checkInt(t *testing.T, db *sql.DB, query string, want int) {
	t.Helper()
	var got int
	if err := db.QueryRow(query).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("%s: got %d, want %d", query, got, want)
	}
}
