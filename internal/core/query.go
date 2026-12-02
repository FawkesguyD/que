package core

import (
	"context"
	"errors"
	"time"
)

const RecentQueryLimit = 20

var (
	ErrHistoryFilter = errors.New("invalid duty history filter")
	errQuerySupport  = errors.New("lesson repository does not support history and audit queries")
)

type HistoryFilter struct {
	Date              string // Exact lesson date, YYYY-MM-DD. Empty means any date.
	GroupID, MemberID int64  // Zero means no filter.
}

type HistoryEntry struct {
	Date, AssignmentType, Result string
	GroupID, MemberID            int64 // Zero means no duty assigned.
}

type HistoryResult struct {
	Entries   []HistoryEntry
	Completed int64 // All completed duties matching the filter, not just the recent entries.
}

type AuditEntry struct {
	OccurredAt, Action, Entity string
	GroupID                    int64
	Actor, Previous, New       string // Admin only.
}

// QueryTx extends the lesson transaction with read-only history and audit queries.
type QueryTx interface {
	DutyHistory(context.Context, HistoryFilter) (HistoryResult, error)
	RecentAudit(ctx context.Context, groupID int64) ([]AuditEntry, error) // Zero is admin scope.
}

func queryViewer(ctx context.Context, tx LessonTx, actor int64) error {
	person, err := tx.Actor(ctx, actor)
	if err != nil {
		return err
	}
	switch person.Role {
	case "member", "commander", "admin":
		return nil
	default:
		return ErrForbidden
	}
}

func (s *Service) GetQueues(ctx context.Context, actor int64) (QueueState, error) {
	var result QueueState
	err := s.repo.WithLessonTx(ctx, func(tx LessonTx) error {
		if err := queryViewer(ctx, tx, actor); err != nil {
			return err
		}
		queues, err := tx.Queues(ctx)
		result = queues.clone()
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Service) GetHistory(ctx context.Context, actor int64, filter HistoryFilter) (HistoryResult, error) {
	if filter.Date != "" {
		if _, err := time.Parse(time.DateOnly, filter.Date); err != nil {
			return HistoryResult{}, ErrHistoryFilter
		}
	}
	if filter.GroupID < 0 || filter.MemberID < 0 {
		return HistoryResult{}, ErrHistoryFilter
	}
	var result HistoryResult
	err := s.repo.WithLessonTx(ctx, func(tx LessonTx) error {
		if err := queryViewer(ctx, tx, actor); err != nil {
			return err
		}
		query, ok := tx.(QueryTx)
		if !ok {
			return errQuerySupport
		}
		var err error
		result, err = query.DutyHistory(ctx, filter)
		return err
	})
	if err != nil {
		return HistoryResult{}, err
	}
	return result, nil
}

func (s *Service) GetAudit(ctx context.Context, actor int64) ([]AuditEntry, error) {
	var result []AuditEntry
	err := s.repo.WithLessonTx(ctx, func(tx LessonTx) error {
		person, err := manager(ctx, tx, actor)
		if err != nil {
			return err
		}
		var group int64
		if person.Role == "commander" {
			group = person.GroupID
			if group <= 0 {
				return ErrForbidden
			}
		}
		query, ok := tx.(QueryTx)
		if !ok {
			return errQuerySupport
		}
		result, err = query.RecentAudit(ctx, group)
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
