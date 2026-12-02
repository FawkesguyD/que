package storage

import (
	"context"
	"database/sql"
	"errors"

	"dutybot/internal/core"
)

func (t *lessonTx) Actor(ctx context.Context, id int64) (core.RosterPerson, error) {
	var p core.RosterPerson
	err := t.tx.QueryRowContext(ctx, `SELECT id, full_name, telegram_username, role, COALESCE(group_id, 0)
		FROM users WHERE id = ? AND active = 1`, id).Scan(&p.ID, &p.Name, &p.Username, &p.Role, &p.GroupID)
	if errors.Is(err, sql.ErrNoRows) {
		return p, core.ErrForbidden
	}
	return p, err
}

func (r *LessonRepository) SchedulerCursor(ctx context.Context, first string) (string, error) {
	if _, err := r.db.ExecContext(ctx, `INSERT INTO runtime_state(key, value) VALUES ('scheduler_date', ?)
		ON CONFLICT(key) DO NOTHING`, first); err != nil {
		return "", err
	}
	var date string
	err := r.db.QueryRowContext(ctx, `SELECT value FROM runtime_state WHERE key = 'scheduler_date'`).Scan(&date)
	return date, err
}

func (r *LessonRepository) AdvanceScheduler(ctx context.Context, next string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE runtime_state SET value = ? WHERE key = 'scheduler_date' AND value < ?`, next, next)
	return err
}

func (r *LessonRepository) ClaimNotification(ctx context.Context, key string) (bool, error) {
	result, err := r.db.ExecContext(ctx, `INSERT INTO scheduler_events(event_key) VALUES (?) ON CONFLICT(event_key) DO NOTHING`, key)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}
