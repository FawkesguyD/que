package telegram

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"dutybot/internal/core"
)

const historyUsage = "/history [date=YYYY-MM-DD] [group=ID] [member=ID] (internal IDs)"

func (b *Bot) handleQuery(ctx context.Context, chatID, actor int64, fields []string) error {
	reply := func(text string) error { return b.send(ctx, chatID, text, &keyboard{Rows: [][]button{{homeButton}}}) }
	cmd := fields[0]
	var filter core.HistoryFilter
	if cmd == "/history" {
		var ok bool
		filter, ok = parseHistoryFilter(fields[1:])
		if !ok {
			return reply("Usage: " + historyUsage)
		}
	} else if len(fields) != 1 {
		return reply("Usage: " + cmd)
	}
	svc := b.app.Service
	if svc == nil {
		return reply("This view is temporarily unavailable.")
	}
	var text strings.Builder
	var err error
	switch cmd {
	case "/queues":
		var queues core.QueueState
		queues, err = svc.GetQueues(ctx, actor)
		text.WriteString("Duty queues (first in line at the top)")
		if len(queues) == 0 {
			text.WriteString("\nNo groups in the queue.")
		}
		for i, group := range queues {
			fmt.Fprintf(&text, "\n\n%d. Group #%d", i+1, group.GroupID)
			if len(group.Members) == 0 {
				text.WriteString("\nNo queued members.")
			}
			for j, id := range group.Members {
				fmt.Fprintf(&text, "\n  %d. %s (#%d)", j+1, b.userName(id), id)
			}
		}
	case "/history":
		var result core.HistoryResult
		result, err = svc.GetHistory(ctx, actor, filter)
		fmt.Fprintf(&text, "Duty history (up to %d recent matches)\nCompleted duties matching filters: %d",
			core.RecentQueryLimit, result.Completed)
		if len(result.Entries) == 0 {
			text.WriteString("\nNo matching history.")
		}
		for _, entry := range result.Entries {
			if entry.Result == "no_duty" {
				fmt.Fprintf(&text, "\n%s: No duty assigned", entry.Date)
			} else {
				fmt.Fprintf(&text, "\n%s: %s (#%d), group #%d (%s; %s)", entry.Date,
					b.userName(entry.MemberID), entry.MemberID, entry.GroupID, entry.AssignmentType, entry.Result)
			}
		}
	case "/audit":
		var entries []core.AuditEntry
		entries, err = svc.GetAudit(ctx, actor)
		fmt.Fprintf(&text, "Audit log (up to %d recent events, UTC)", core.RecentQueryLimit)
		if len(entries) == 0 {
			text.WriteString("\nNo audit events in your scope.")
		}
		for _, entry := range entries {
			fmt.Fprintf(&text, "\n\n%s | %s | %s", entry.OccurredAt, entry.Action, entry.Entity)
			if entry.GroupID != 0 {
				fmt.Fprintf(&text, " | group #%d", entry.GroupID)
			}
			if entry.Actor != "" {
				fmt.Fprintf(&text, "\nActor: %s", entry.Actor)
			}
			if entry.Previous != "" {
				fmt.Fprintf(&text, "\nBefore: %s", entry.Previous)
			}
			if entry.New != "" {
				fmt.Fprintf(&text, "\nAfter: %s", entry.New)
			}
		}
	}
	switch {
	case err == nil:
		return reply(text.String())
	case errors.Is(err, core.ErrForbidden):
		return reply("You are not allowed to view this information.")
	case errors.Is(err, core.ErrHistoryFilter):
		return reply("Usage: " + historyUsage)
	default:
		return errors.Join(err, reply("This view is temporarily unavailable."))
	}
}

func parseHistoryFilter(args []string) (core.HistoryFilter, bool) {
	var filter core.HistoryFilter
	for _, arg := range args {
		key, value, ok := strings.Cut(arg, "=")
		if !ok || value == "" {
			return filter, false
		}
		var target *int64
		switch key {
		case "date":
			if filter.Date != "" {
				return filter, false
			}
			filter.Date = value
			continue
		case "group":
			target = &filter.GroupID
		case "member":
			target = &filter.MemberID
		default:
			return filter, false
		}
		id, err := strconv.ParseInt(value, 10, 64)
		if *target != 0 || err != nil || id <= 0 {
			return filter, false
		}
		*target = id
	}
	return filter, true
}
