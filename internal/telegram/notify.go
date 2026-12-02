package telegram

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"dutybot/internal/core"
)

// Notify sends a scheduled report to the configured notification chat.
func (b *Bot) Notify(ctx context.Context, w core.LessonWindow, kind string) error {
	var morning bool
	switch kind {
	case "morning", "morning_notification":
		morning = true
	case "attendance", "attendance_notification":
	default:
		return errors.New("telegram: unsupported notification kind")
	}
	if b.app.ChatID == 0 || b.app.Service == nil || (morning && b.app.Calendar == nil) {
		return errors.New("telegram: notification is not configured")
	}
	windows := []core.LessonWindow{w}
	if morning {
		for _, next := range b.app.Calendar.Windows(w.Start) {
			if windowDate(next) > windowDate(w) {
				windows = append(windows, next)
			}
		}
		slices.SortFunc(windows, compareWindows)
	}
	entries, err := b.app.Service.GetSchedule(ctx, windows)
	if err != nil {
		return err
	}
	current := entries[0]
	if current.Lesson.Status == "cancelled" || current.Lesson.Status == "completed" {
		return nil
	}
	attendance, err := b.app.Service.AttendanceForLesson(ctx, w)
	if err != nil {
		return err
	}

	type group struct{ absent, pending []string }
	groups := make(map[int64]group)
	var absent, pending, total int
	for _, u := range b.app.Roster {
		if u.Role != "member" {
			continue
		}
		total++
		g := groups[u.GroupID]
		name := u.Name
		if name == "" {
			name = fmt.Sprintf("Участник №%d", u.ID)
		}
		switch attendance[u.ID] {
		case "absent", "confirmed_absent":
			absent++
			g.absent = append(g.absent, name)
		case "present", "forced_present":
		default:
			pending++
			g.pending = append(g.pending, name)
		}
		groups[u.GroupID] = g
	}
	var groupIDs []int64
	for id := range groups {
		groupIDs = append(groupIDs, id)
	}
	slices.Sort(groupIDs)

	var text strings.Builder
	var keys *keyboard
	title := "Посещаемость"
	if morning {
		title = "Утренний опрос"
	}
	fmt.Fprintf(&text, "%s · %s", title, dateLabel(w))
	if b.app.TestMode {
		text.WriteString(" · тест")
	}
	fmt.Fprintf(&text, "\n\nВсего: %d · Отсутствуют: %d\nНе ответили: %d\n\nДежурный: %s", total, absent, pending, b.dutyName(current.Lesson.Duty))
	writeGroupList := func(title string, count int, namesFor func(group) []string) {
		if count == 0 {
			return
		}
		fmt.Fprintf(&text, "\n\n%s", title)
		for _, id := range groupIDs {
			names := namesFor(groups[id])
			if len(names) != 0 {
				slices.Sort(names)
				fmt.Fprintf(&text, "\nГруппа %d: %s", id, strings.Join(names, ", "))
			}
		}
	}
	writeGroupList("Не будут", absent, func(g group) []string { return g.absent })
	writeGroupList("Ждём ответ", pending, func(g group) []string { return g.pending })
	if morning {
		date := windowDate(w)
		keys = &keyboard{Rows: [][]button{{
			{"Буду", attendanceVotePrefix + "present:" + date},
			{"Не буду", attendanceVotePrefix + "absent:" + date},
		}}}
		for _, entry := range entries[1:] {
			if entry.Lesson.Status != "cancelled" && entry.Lesson.Status != "completed" {
				fmt.Fprintf(&text, "\n\nДалее: %s", b.scheduleLine(entry))
				break
			}
		}
	}
	err = b.sendTo(ctx, b.app.ChatID, b.app.ThreadID, text.String(), keys)
	if morning && b.app.PersonalMorning && !b.app.TestMode {
		deliveryCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		for _, id := range slices.Sorted(maps.Keys(b.app.Users)) {
			if deliveryCtx.Err() != nil {
				if b.app.Logger != nil && ctx.Err() == nil {
					b.app.Logger.Warn("personal morning delivery timed out")
				}
				break
			}
			recipientCtx, stop := context.WithTimeout(deliveryCtx, 4*time.Second)
			sendErr := b.sendPersonalMorning(recipientCtx, id, b.app.Users[id], current, entries[1:], attendance)
			stop()
			if sendErr != nil && b.app.Logger != nil && ctx.Err() == nil {
				b.app.Logger.Warn("could not send personal morning alert", "error", sendErr)
			}
		}
	}
	return err
}

func (b *Bot) sendPersonalMorning(ctx context.Context, chatID int64, u User, entry core.ScheduleEntry, later []core.ScheduleEntry, attendance core.Attendance) error {
	var text strings.Builder
	w := entry.Window
	fmt.Fprintf(&text, "Утренний алерт · %s", dateLabel(w))
	if b.app.TestMode {
		text.WriteString(" · тест")
	}
	var keys *keyboard
	if u.Role == "member" {
		fmt.Fprintf(&text, "\n\nВаш ответ: %s\nДежурный: %s", attendanceLabel(attendance[u.ID]), b.dutyName(entry.Lesson.Duty))
		if b.now().Before(w.Lock) {
			keys = &keyboard{Rows: [][]button{voteRow(w, personalVotePrefix)}}
		}
	} else if u.Role == "admin" {
		text.WriteString("\n\nДежурства\n" + b.adminUpcoming(ctx, u.ID, entry, later))
		keys = adminAlertKeys(entry, b.now())
	} else if u.Role == "commander" {
		for _, group := range b.personalGroupIDs(u) {
			var absent, pending []string
			var total int
			for _, p := range b.app.Roster {
				if p.Role != "member" || p.GroupID != group {
					continue
				}
				total++
				switch attendance[p.ID] {
				case "absent", "confirmed_absent":
					absent = append(absent, b.userName(p.ID))
				case "present", "forced_present":
				default:
					pending = append(pending, b.userName(p.ID))
				}
			}
			fmt.Fprintf(&text, "\n\nГруппа %d\nВсего: %d · Отсутствуют: %d · Не ответили: %d", group, total, len(absent), len(pending))
			for i, names := range [][]string{absent, pending} {
				if len(names) != 0 {
					slices.Sort(names)
					fmt.Fprintf(&text, "\n%s: %s", [...]string{"Не будут", "Ждём ответ"}[i], strings.Join(names, ", "))
				}
			}
		}
	}
	return b.send(ctx, chatID, text.String(), keys)
}

func adminAlertKeys(entry core.ScheduleEntry, now time.Time) *keyboard {
	if entry.Lesson.Duty == nil || !now.Before(entry.Window.Lock) ||
		(entry.Lesson.Status != "scheduled" && entry.Lesson.Status != "in_progress") {
		return nil
	}
	return &keyboard{Rows: [][]button{{{"Следующий дежурный", fmt.Sprintf("ui:skip_duty:%s:%d", windowDate(entry.Window), entry.Lesson.Duty.UserID)}}}}
}

func (b *Bot) personalGroupIDs(u User) []int64 {
	if u.Role == "commander" {
		return []int64{u.GroupID}
	}
	groups := make(map[int64]bool)
	for _, p := range b.app.Roster {
		if p.Role == "member" {
			groups[p.GroupID] = true
		}
	}
	return slices.Sorted(maps.Keys(groups))
}
