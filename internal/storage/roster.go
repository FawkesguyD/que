package storage

import (
	"context"
	"database/sql"
	"fmt"

	"dutybot/internal/core"
)

// SyncRoster applies a validated configuration and keeps existing queue positions.
func SyncRoster(ctx context.Context, db *sql.DB, roster core.Roster) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var changed int64
	exec := func(query string, args ...any) error {
		result, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		changed += n
		return err
	}
	for _, id := range roster.Groups {
		if err := exec(`INSERT INTO groups(id, queue_position)
			VALUES (?, (SELECT COALESCE(MAX(queue_position), 0) + 1 FROM groups))
			ON CONFLICT(id) DO NOTHING`, id); err != nil {
			return fmt.Errorf("sync group %d: %w", id, err)
		}
	}
	seen := make(map[int64]bool, len(roster.People))
	for _, p := range roster.People {
		seen[p.ID] = true
		var group any
		if p.GroupID != 0 {
			group = p.GroupID
		}
		// A slot survives only if the same active member stays in the same group.
		if err := exec(`INSERT INTO users(id, full_name, telegram_username, role, group_id, queue_position, active)
			VALUES (?1, ?2, ?3, ?4, ?5, CASE WHEN ?4 = 'member' THEN
				(SELECT COALESCE(MAX(queue_position), 0) + 1 FROM users WHERE group_id = ?5) END, 1)
			ON CONFLICT(id) DO UPDATE SET full_name = excluded.full_name,
				telegram_username = excluded.telegram_username, role = excluded.role, group_id = excluded.group_id,
				queue_position = CASE WHEN users.active = 1 AND users.role = 'member' AND users.group_id = excluded.group_id
					AND excluded.role = 'member' THEN COALESCE(users.queue_position, excluded.queue_position)
					ELSE excluded.queue_position END,
				active = 1
			WHERE users.active = 0 OR users.full_name <> excluded.full_name
				OR users.telegram_username COLLATE BINARY <> excluded.telegram_username
				OR users.role <> excluded.role OR users.group_id IS NOT excluded.group_id
				OR (users.queue_position IS NULL) <> (excluded.queue_position IS NULL)`, p.ID, p.Name, p.Username, p.Role, group); err != nil {
			return fmt.Errorf("sync user %d: %w", p.ID, err)
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM users WHERE active = 1`)
	if err != nil {
		return err
	}
	var removed []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		if !seen[id] {
			removed = append(removed, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range removed {
		if err := exec(`UPDATE users SET active = 0, queue_position = NULL WHERE id = ?`, id); err != nil {
			return err
		}
	}
	if changed != 0 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO audit_log(actor, action, entity, new_state)
			VALUES ('system', 'config.sync', 'roster', ?)`, fmt.Sprintf(`{"changed_rows":%d}`, changed)); err != nil {
			return err
		}
	}
	return tx.Commit()
}
