package storage

import (
	"context"

	"dutybot/internal/core"
)

var _ core.QueryTx = (*lessonTx)(nil)

func (t *lessonTx) DutyHistory(ctx context.Context, filter core.HistoryFilter) (core.HistoryResult, error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT date, COALESCE(group_id, 0), COALESCE(member_id, 0),
		COALESCE(assignment_type, ''), result, COUNT(*) FILTER (WHERE result = 'completed') OVER ()
		FROM duty_history
		WHERE (?1 = '' OR date = ?1) AND (?2 = 0 OR group_id = ?2) AND (?3 = 0 OR member_id = ?3)
		ORDER BY date DESC, id DESC LIMIT ?4`, filter.Date, filter.GroupID, filter.MemberID, core.RecentQueryLimit)
	if err != nil {
		return core.HistoryResult{}, err
	}
	defer rows.Close()
	var result core.HistoryResult
	for rows.Next() {
		var entry core.HistoryEntry
		if err := rows.Scan(&entry.Date, &entry.GroupID, &entry.MemberID, &entry.AssignmentType,
			&entry.Result, &result.Completed); err != nil {
			return core.HistoryResult{}, err
		}
		result.Entries = append(result.Entries, entry)
	}
	return result, rows.Err()
}

func (t *lessonTx) RecentAudit(ctx context.Context, groupID int64) ([]core.AuditEntry, error) {
	query := `SELECT occurred_at, action, entity, COALESCE(group_id, 0), actor,
		COALESCE(previous_state, ''), COALESCE(new_state, '') FROM audit_log
		ORDER BY occurred_at DESC, id DESC LIMIT ?`
	args := []any{core.RecentQueryLimit}
	if groupID != 0 {
		// Legacy duty snapshots record event-time groups. Do not use current roster
		// membership to infer scope for older attendance or assignment changes.
		// Match only known lesson actions; never project actors or raw snapshots.
		query = `WITH duty_states AS (
			SELECT id, occurred_at, action, entity, group_id,
				CASE WHEN json_valid(previous_state) THEN CASE
					WHEN json_type(previous_state, '$.Duty') = 'null' THEN 0
					WHEN json_type(previous_state, '$.Duty.GroupID') = 'integer'
					THEN NULLIF(json_extract(previous_state, '$.Duty.GroupID'), 0) END END AS old_group,
				CASE WHEN json_valid(new_state) THEN CASE
					WHEN json_type(new_state, '$.Duty') = 'null' THEN 0
					WHEN json_type(new_state, '$.Duty.GroupID') = 'integer'
					THEN NULLIF(json_extract(new_state, '$.Duty.GroupID'), 0) END END AS new_group
			FROM audit_log WHERE action IN ('duty.assign_auto', 'duty.assign_manual',
				'duty.remove_manual', 'duty.lock', 'duty.complete')
		), scoped AS (
			SELECT id, occurred_at, action, entity FROM duty_states
			WHERE (group_id IS NULL OR group_id = ?1)
				AND old_group IN (0, ?1) AND new_group IN (0, ?1)
				AND (old_group = ?1 OR new_group = ?1)
			UNION ALL
			SELECT id, occurred_at, action, entity FROM audit_log
			WHERE group_id = ?1 AND action IN ('attendance.mark_absent', 'attendance.cancel_absence',
				'attendance.set', 'attendance.confirm_absence', 'attendance.force_present')
		)
		SELECT occurred_at, action, entity, ?1, '', '', '' FROM scoped
		WHERE entity GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'
		ORDER BY occurred_at DESC, id DESC LIMIT ?2`
		args = []any{groupID, core.RecentQueryLimit}
	}
	rows, err := t.tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []core.AuditEntry
	for rows.Next() {
		var entry core.AuditEntry
		if err := rows.Scan(&entry.OccurredAt, &entry.Action, &entry.Entity, &entry.GroupID,
			&entry.Actor, &entry.Previous, &entry.New); err != nil {
			return nil, err
		}
		result = append(result, entry)
	}
	return result, rows.Err()
}
