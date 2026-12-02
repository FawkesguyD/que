package storage

import (
	"context"
	"database/sql"
	"time"

	"dutybot/internal/core"
)

// LessonRepository persists the lesson lifecycle in SQLite.
type LessonRepository struct {
	db *sql.DB
}

var _ core.LessonRepository = (*LessonRepository)(nil)
var _ core.LessonTx = (*lessonTx)(nil)

func NewLessonRepository(db *sql.DB) *LessonRepository {
	return &LessonRepository{db: db}
}

func (r *LessonRepository) WithLessonTx(ctx context.Context, fn func(core.LessonTx) error) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(&lessonTx{tx: tx}); err != nil {
		return err
	}
	return tx.Commit()
}

type lessonTx struct {
	tx *sql.Tx
}

func (t *lessonTx) Lesson(ctx context.Context, date string) (core.Lesson, error) {
	l := core.Lesson{Date: date}
	var group, member sql.NullInt64
	var assignment sql.NullString
	err := t.tx.QueryRowContext(ctx, `SELECT status, assigned_group_id, assigned_member_id, assignment_type
		FROM lessons WHERE date = ?`, date).Scan(&l.Status, &group, &member, &assignment)
	if err == sql.ErrNoRows {
		return core.Lesson{Date: date, Status: "scheduled"}, nil
	}
	if err != nil {
		return core.Lesson{}, err
	}
	if group.Valid && member.Valid {
		l.Duty = &core.Duty{GroupID: group.Int64, UserID: member.Int64}
	}
	l.AssignmentType = assignment.String
	return l, nil
}

func (t *lessonTx) SaveLesson(ctx context.Context, l core.Lesson) error {
	var group, member any
	if l.Duty != nil {
		group, member = l.Duty.GroupID, l.Duty.UserID
	}
	_, err := t.tx.ExecContext(ctx, `INSERT INTO lessons (date, status, assigned_group_id, assigned_member_id, assignment_type)
		VALUES (?, ?, ?, ?, NULLIF(?, ''))
		ON CONFLICT(date) DO UPDATE SET status = excluded.status, assigned_group_id = excluded.assigned_group_id,
			assigned_member_id = excluded.assigned_member_id, assignment_type = excluded.assignment_type`,
		l.Date, l.Status, group, member, l.AssignmentType)
	return err
}

func (t *lessonTx) Queues(ctx context.Context) (core.QueueState, error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT g.id, u.id FROM groups AS g
		LEFT JOIN users AS u ON u.group_id = g.id AND u.active = 1 AND u.role = 'member' AND u.queue_position IS NOT NULL
		WHERE g.queue_position IS NOT NULL
		ORDER BY g.queue_position, u.queue_position`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var queues core.QueueState
	for rows.Next() {
		var group int64
		var member sql.NullInt64
		if err := rows.Scan(&group, &member); err != nil {
			return nil, err
		}
		if len(queues) == 0 || queues[len(queues)-1].GroupID != group {
			queues = append(queues, core.GroupQueue{GroupID: group})
		}
		if member.Valid {
			last := &queues[len(queues)-1]
			last.Members = append(last.Members, member.Int64)
		}
	}
	return queues, rows.Err()
}

func (t *lessonTx) SaveQueues(ctx context.Context, queues core.QueueState) error {
	// Clear occupied positions first so swaps cannot hit the unique constraints.
	if _, err := t.tx.ExecContext(ctx, `UPDATE groups SET queue_position = NULL WHERE queue_position IS NOT NULL`); err != nil {
		return err
	}
	if _, err := t.tx.ExecContext(ctx, `UPDATE users SET queue_position = NULL WHERE queue_position IS NOT NULL`); err != nil {
		return err
	}
	for i, group := range queues {
		if _, err := t.tx.ExecContext(ctx, `UPDATE groups SET queue_position = ? WHERE id = ?`, i+1, group.GroupID); err != nil {
			return err
		}
		for j, member := range group.Members {
			if _, err := t.tx.ExecContext(ctx, `UPDATE users SET queue_position = ?
				WHERE id = ? AND group_id = ? AND active = 1 AND role = 'member'`, j+1, member, group.GroupID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (t *lessonTx) Attendance(ctx context.Context, date string) (core.Attendance, error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT member_id, status FROM attendance
		WHERE lesson_id = (SELECT id FROM lessons WHERE date = ?)`, date)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	attendance := make(core.Attendance)
	for rows.Next() {
		var member int64
		var status string
		if err := rows.Scan(&member, &status); err != nil {
			return nil, err
		}
		attendance[member] = status
	}
	return attendance, rows.Err()
}

func (t *lessonTx) SaveAttendance(ctx context.Context, date string, member int64, status string) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO attendance (lesson_id, member_id, status)
		VALUES ((SELECT id FROM lessons WHERE date = ?), ?, ?)
		ON CONFLICT(lesson_id, member_id) DO UPDATE SET status = excluded.status`, date, member, status)
	return err
}

func (t *lessonTx) WriteHistory(ctx context.Context, l core.Lesson, completedAt time.Time) error {
	var group, member, assignment any
	result := "no_duty"
	if l.Duty != nil {
		group, member = l.Duty.GroupID, l.Duty.UserID
		assignment = l.AssignmentType
		result = "completed"
	}
	_, err := t.tx.ExecContext(ctx, `INSERT INTO duty_history (lesson_id, date, group_id, member_id, assignment_type, result, completed_at)
		VALUES ((SELECT id FROM lessons WHERE date = ?), ?, ?, ?, ?, ?, ?)`,
		l.Date, l.Date, group, member, assignment, result, completedAt.UTC().Format(time.RFC3339Nano))
	return err
}

func (t *lessonTx) Audit(ctx context.Context, actor, action, date, previousJSON, newJSON string) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO audit_log (actor, action, entity, previous_state, new_state)
		VALUES (?, ?, ?, ?, ?)`, actor, action, date, previousJSON, newJSON)
	return err
}

func (t *lessonTx) MarkEvent(ctx context.Context, date, action string) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO scheduler_events (event_key) VALUES (?)
		ON CONFLICT(event_key) DO NOTHING`, date+":"+action)
	return err
}
