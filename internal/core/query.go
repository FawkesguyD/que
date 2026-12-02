package core

import (
	"cmp"
	"context"
	"errors"
	"slices"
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

type LessonAbsences struct {
	Date   string
	Groups []GroupAbsences
}

type GroupAbsences struct {
	GroupID   int64
	Total     int
	MemberIDs []int64
}

// HomeAbsences returns the latest completed lesson and up to two upcoming
// lessons for captains, scoped to their group. Admins get only the first
// upcoming lesson, across all groups.
func (s *Service) HomeAbsences(ctx context.Context, actor int64, upcoming []LessonWindow) ([]LessonAbsences, error) {
	var result []LessonAbsences
	err := s.repo.WithLessonTx(ctx, func(tx LessonTx) error {
		person, err := manager(ctx, tx, actor)
		if err != nil {
			return err
		}
		queues, err := tx.Queues(ctx)
		if err != nil {
			return err
		}
		queues = slices.Clone(queues)
		slices.SortFunc(queues, func(a, b GroupQueue) int { return cmp.Compare(a.GroupID, b.GroupID) })
		read := func(date string) (LessonAbsences, error) {
			row := LessonAbsences{Date: date}
			attendance, err := tx.Attendance(ctx, date)
			if err != nil {
				return row, err
			}
			for _, group := range queues {
				if person.Role == "commander" && group.GroupID != person.GroupID {
					continue
				}
				stats := GroupAbsences{GroupID: group.GroupID, Total: len(group.Members)}
				for _, id := range group.Members {
					if attendance[id] == "absent" || attendance[id] == "confirmed_absent" {
						stats.MemberIDs = append(stats.MemberIDs, id)
					}
				}
				row.Groups = append(row.Groups, stats)
			}
			return row, nil
		}
		limit := 1
		if person.Role == "commander" {
			limit = 2
			query, ok := tx.(QueryTx)
			if !ok {
				return errQuerySupport
			}
			history, err := query.DutyHistory(ctx, HistoryFilter{})
			if err != nil {
				return err
			}
			// Keep the first slot for history, even if none has completed yet.
			result = append(result, LessonAbsences{})
			if len(history.Entries) != 0 {
				result[0], err = read(history.Entries[0].Date)
				if err != nil {
					return err
				}
			}
		}
		for _, w := range upcoming[:min(limit, len(upcoming))] {
			date, err := w.date()
			if err != nil {
				return err
			}
			row, err := read(date)
			if err != nil {
				return err
			}
			result = append(result, row)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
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
