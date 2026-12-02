package telegram

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"dutybot/internal/core"
)

var homeButton = button{"Главное меню", "ui:home"}

func calendarKeys(entries []core.ScheduleEntry) *keyboard {
	k := &keyboard{}
	for i, e := range entries {
		key := button{dateLabel(e.Window), "ui:day:" + e.Lesson.Date}
		if e.Lesson.Status == "cancelled" {
			key.Text += " (отмена)"
		}
		if i%2 == 0 {
			k.Rows = append(k.Rows, []button{key})
		} else {
			k.Rows[len(k.Rows)-1] = append(k.Rows[len(k.Rows)-1], key)
		}
	}
	k.Rows = append(k.Rows, []button{homeButton})
	return k
}

func dateLabel(w core.LessonWindow) string {
	days := [...]string{"Вс", "Пн", "Вт", "Ср", "Чт", "Пт", "Сб"}
	return days[w.Start.Weekday()] + " " + w.Start.Format("02.01")
}

func canManage(u User) bool { return u.Role == "admin" || u.Role == "commander" }

func (b *Bot) home(ctx context.Context, u User, entries []core.ScheduleEntry, now time.Time) (string, *keyboard) {
	text := "Дежурства"
	if b.app.TestMode {
		text = fmt.Sprintf("Тестовый режим: %s (%s, user_id %d)\n\n%s", u.Name, u.Role, u.ID, text)
	}
	k := &keyboard{Rows: [][]button{{{"Расписание", "ui:calendar"}}, {{"Очереди", "ui:queues"}, {"История", "ui:history"}}}}
	if canManage(u) {
		k.Rows = append(k.Rows, []button{{"Журнал", "ui:audit"}})
	}
	if b.app.TestMode {
		k.Rows = append(k.Rows, []button{{"Тестовые сообщения", "ui:test_messages"}})
	}
	if u.Role == "admin" {
		var upcoming []core.ScheduleEntry
		for _, e := range entries {
			if now.Before(e.Window.Start) && e.Lesson.Status != "cancelled" && e.Lesson.Status != "completed" {
				upcoming = append(upcoming, e)
				if len(upcoming) == 2 {
					break
				}
			}
		}
		if len(upcoming) == 0 {
			return text + "\n\nНет предстоящих занятий.", k
		}
		k.Rows = append(k.Rows, []button{{"Посещаемость · " + dateLabel(upcoming[0].Window), "ui:attendance:" + windowDate(upcoming[0].Window)}})
		return text + "\n\n" + b.adminUpcoming(ctx, u.ID, upcoming[0], upcoming[1:]), k
	}
	targets := attendanceTargets(entries, now)
	var upcoming []core.LessonWindow
	if canManage(u) {
		for _, e := range entries {
			if now.Before(e.Window.Start) && e.Lesson.Status != "cancelled" && e.Lesson.Status != "completed" {
				upcoming = append(upcoming, e.Window)
				if len(upcoming) == 2 {
					break
				}
			}
		}
	}
	if u.Role == "member" || u.Role == "commander" {
		next := "В текущем расписании дежурства нет."
		foundDuty := false
		for _, e := range entries {
			if !now.Before(e.Window.Start) || e.Lesson.Status == "cancelled" || e.Lesson.Status == "completed" {
				continue
			}
			duty := e.Lesson.Duty
			if foundDuty || duty == nil || (u.Role == "member" && duty.UserID != u.ID) || (u.Role == "commander" && duty.GroupID != u.GroupID) {
				continue
			}
			foundDuty = true
			next = dateLabel(e.Window)
			if u.Role == "commander" {
				next += " · " + b.userName(duty.UserID)
			}
			if e.Lesson.Status == "locked" {
				next += " · подтверждено"
			} else {
				next += " · предварительно"
			}
		}
		if u.Role == "member" {
			text += "\n\nМоё следующее дежурство\n" + next
		} else {
			text += fmt.Sprintf("\n\nГруппа %d\nСледующее дежурство\n%s", u.GroupID, next)
		}
	}
	if canManage(u) {
		text += "\n\nОтсутствия"
		rows, err := b.app.Service.HomeAbsences(ctx, u.ID, upcoming)
		if err != nil {
			text += "\nСводка временно недоступна."
		} else {
			text += b.formatHomeAbsences(rows)
		}
		var dates []button
		for _, w := range upcoming {
			dates = append(dates, button{"Посещаемость · " + dateLabel(w), "ui:attendance:" + windowDate(w)})
		}
		if len(dates) != 0 {
			k.Rows = append(k.Rows, dates)
		}
	}
	if u.Role == "member" {
		for _, e := range targets {
			if selfAttendanceOpen(e, u, now) {
				k.Rows = append(k.Rows, voteRow(e.Window, "ui:"))
			}
		}
	}
	return text, k
}

func (b *Bot) adminUpcoming(ctx context.Context, actor int64, current core.ScheduleEntry, later []core.ScheduleEntry) string {
	var text strings.Builder
	fmt.Fprintf(&text, "Ближайшее: %s\nСледующее: ", b.scheduleLine(current))
	next := slices.IndexFunc(later, func(e core.ScheduleEntry) bool {
		return e.Lesson.Status != "cancelled" && e.Lesson.Status != "completed"
	})
	if next >= 0 {
		text.WriteString(b.scheduleLine(later[next]))
	} else {
		text.WriteString("нет в расписании")
	}
	fmt.Fprintf(&text, "\n\nПосещаемость · %s", dateLabel(current.Window))
	rows, err := b.app.Service.HomeAbsences(ctx, actor, []core.LessonWindow{current.Window})
	if err != nil || len(rows) == 0 {
		return text.String() + "\nСводка временно недоступна."
	}
	var total, absent int
	for _, group := range rows[0].Groups {
		total += group.Total
		absent += len(group.MemberIDs)
	}
	fmt.Fprintf(&text, "\nВсего: %d · Отсутствуют: %d\n", total, absent)
	for _, group := range rows[0].Groups {
		fmt.Fprintf(&text, "\nГр. %d: отсутствуют %d из %d", group.GroupID, len(group.MemberIDs), group.Total)
	}
	return text.String()
}

func (b *Bot) formatHomeAbsences(rows []core.LessonAbsences) string {
	var text strings.Builder
	for i, row := range rows {
		if row.Date == "" {
			text.WriteString("\n← Нет завершённых занятий")
			continue
		}
		date, err := time.Parse(time.DateOnly, row.Date)
		if err != nil {
			continue
		}
		arrow := "→"
		if i == 0 {
			arrow = "←"
		}
		label := dateLabel(core.LessonWindow{Start: date})
		fmt.Fprintf(&text, "\n%s %s · ", arrow, label)
		if len(row.Groups) == 0 || len(row.Groups[0].MemberIDs) == 0 {
			text.WriteString("нет отметок об отсутствии")
			continue
		}
		names := make([]string, 0, len(row.Groups[0].MemberIDs))
		for _, id := range row.Groups[0].MemberIDs {
			names = append(names, b.userName(id))
		}
		slices.Sort(names)
		fmt.Fprintf(&text, "%d: %s", len(names), strings.Join(names, ", "))
	}
	if len(rows) == 1 {
		text.WriteString("\n→ Нет предстоящих занятий")
	}
	return text.String()
}

func selfAttendanceOpen(e core.ScheduleEntry, u User, now time.Time) bool {
	if !now.Before(e.Window.End) {
		return false
	}
	if e.Lesson.Status == "locked" {
		return e.Lesson.Duty == nil || e.Lesson.Duty.UserID != u.ID
	}
	return (e.Lesson.Status == "scheduled" || e.Lesson.Status == "in_progress") && now.Before(e.Window.Lock)
}

func voteRow(w core.LessonWindow, prefix string) []button {
	date := windowDate(w)
	return []button{{"Буду · " + dateLabel(w), prefix + "present:" + date}, {"Не буду · " + dateLabel(w), prefix + "absent:" + date}}
}

func (b *Bot) navigate(ctx context.Context, cb *callback, u User, answer func(string) error) error {
	parts := strings.Split(cb.Data, ":")
	action := parts[1]
	stale := func() error { return answer("Кнопка устарела. Откройте /start.") }
	show := func(text string, keys *keyboard, ack string) error {
		ackErr := answer(ack)
		if cb.Message.ID > 0 && len([]rune(text)) <= 2000 {
			editErr := b.request(ctx, "editMessageText", struct {
				ChatID    int64     `json:"chat_id"`
				MessageID int64     `json:"message_id"`
				Text      string    `json:"text"`
				Keys      *keyboard `json:"reply_markup"`
			}{cb.Message.Chat.ID, cb.Message.ID, text, keys}, nil)
			return errors.Join(ackErr, editErr)
		}
		return errors.Join(ackErr, b.send(ctx, cb.Message.Chat.ID, text, keys))
	}
	if len(parts) == 2 && (action == "queues" || action == "history" || action == "audit") {
		if action == "audit" && !canManage(u) {
			return answer("Нет доступа.")
		}
		return errors.Join(answer(""), b.handleQuery(ctx, cb.Message.Chat.ID, u.ID, []string{"/" + action}))
	}
	now := b.now()
	entries, err := b.schedule(ctx, now)
	if err != nil {
		return errors.Join(err, answer("Расписание временно недоступно."))
	}
	if len(parts) == 2 {
		switch action {
		case "home":
			text, keys := b.home(ctx, u, entries, now)
			return show(text, keys, "")
		case "calendar":
			return show(b.scheduleText(entries), calendarKeys(entries), "")
		case "test_messages":
			if !b.app.TestMode {
				return stale()
			}
			label := "Утренний алерт в личку"
			if b.app.ChatID < 0 {
				label = "Утренний алерт в группу"
				if b.app.ThreadID > 0 {
					label = "Утренний алерт в тему"
				}
			}
			keys := &keyboard{Rows: [][]button{{{label, "ui:preview"}}, {{"Персональный алерт по роли", "ui:personal_preview"}}, {homeButton}}}
			return show("Тестовые сообщения", keys, "")
		case "preview", "personal_preview":
			if !b.app.TestMode {
				return stale()
			}
			for i, entry := range entries {
				if now.Before(entry.Window.Lock) && (entry.Lesson.Status == "scheduled" || entry.Lesson.Status == "in_progress") {
					sendCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
					defer cancel()
					if action == "personal_preview" {
						attendance, err := b.app.Service.AttendanceForLesson(sendCtx, entry.Window)
						if err == nil {
							err = b.sendPersonalMorning(sendCtx, cb.Message.Chat.ID, u, entry, entries[i+1:], attendance)
						}
						if err != nil {
							return errors.Join(err, answer("Не удалось отправить персональный алерт."))
						}
						return answer("Персональный алерт отправлен.")
					}
					if err := b.Notify(sendCtx, entry.Window, "morning"); err != nil {
						if b.app.ThreadID > 0 {
							return errors.Join(err, answer("Не удалось отправить алерт. Проверьте ID группы, ID темы и права бота."))
						}
						if b.app.ChatID < 0 {
							return errors.Join(err, answer("Не удалось отправить алерт. Проверьте TEST_TELEGRAM_CHAT_ID и право бота писать в группе."))
						}
						return errors.Join(err, answer("Не удалось отправить алерт в личный чат."))
					}
					if b.app.ThreadID > 0 {
						return answer("Тестовый алерт отправлен в тему.")
					}
					if b.app.ChatID < 0 {
						return answer("Тестовый алерт отправлен в группу.")
					}
					return answer("Тестовый алерт отправлен в личный чат.")
				}
			}
			return answer("Нет занятия с открытым опросом.")
		}
		return stale()
	}
	date := parts[2]
	i := slices.IndexFunc(entries, func(e core.ScheduleEntry) bool { return e.Lesson.Date == date })
	if i < 0 {
		return stale()
	}
	e := entries[i]
	w := e.Window
	svc := b.app.Service
	back := &keyboard{Rows: [][]button{{{"К расписанию", "ui:calendar"}, homeButton}}}
	result := ""
	var opErr error
	switch {
	case u.Role == "admin" && action == "skip_duty" && len(parts) == 4:
		expected, err := strconv.ParseInt(parts[3], 10, 64)
		if err != nil || expected <= 0 {
			return stale()
		}
		if err := svc.SkipDuty(ctx, w, u.ID, expected); err != nil {
			switch {
			case errors.Is(err, core.ErrDutyChanged):
				return answer("Дежурный уже изменился. Откройте /menu.")
			case errors.Is(err, core.ErrLessonState), errors.Is(err, core.ErrForbidden):
				return answer("Заменить дежурного уже нельзя.")
			default:
				return errors.Join(err, answer("Не удалось заменить дежурного."))
			}
		}
		fresh, err := b.schedule(ctx, b.now())
		if err != nil {
			return errors.Join(err, answer("Отсутствие отмечено. Проверьте расписание в /menu."))
		}
		i := slices.IndexFunc(fresh, func(e core.ScheduleEntry) bool { return e.Lesson.Date == date })
		if i < 0 {
			return answer("Отсутствие отмечено.")
		}
		ack := "Новый дежурный: " + b.dutyName(fresh[i].Lesson.Duty)
		if fresh[i].Lesson.Duty == nil {
			ack = "Отсутствие отмечено. Замены нет."
		}
		keys := adminAlertKeys(fresh[i], b.now())
		if keys == nil {
			keys = &keyboard{Rows: [][]button{{homeButton}}}
		}
		return show("Дежурства\n"+b.adminUpcoming(ctx, u.ID, fresh[i], fresh[i+1:]), keys, ack)
	case len(parts) == 3 && action == "day":
	case len(parts) == 3 && (action == "present" || action == "absent"):
		if u.Role != "member" || !selfAttendanceOpen(e, u, now) || !slices.ContainsFunc(attendanceTargets(entries, now), func(v core.ScheduleEntry) bool { return v.Lesson.Date == date }) {
			return stale()
		}
		if action == "present" {
			opErr = svc.CancelAbsence(ctx, w, u.ID)
			result = "Отмечено: буду."
		} else {
			opErr = svc.MarkAbsent(ctx, w, u.ID)
			result = "Отмечено: не буду."
		}
	case canManage(u) && (action == "attendance" || action == "duty") && len(parts) == 3:
		attendance, err := svc.ScopedAttendanceForLesson(ctx, w, u.ID)
		if err != nil {
			return errors.Join(err, answer("Не удалось открыть список."))
		}
		keys := &keyboard{}
		var report strings.Builder
		fmt.Fprintf(&report, "%s · %s", map[string]string{"attendance": "Посещаемость", "duty": "Выбор дежурного"}[action], dateLabel(w))
		open := now.Before(w.Lock) && (e.Lesson.Status == "scheduled" || e.Lesson.Status == "in_progress")
		for _, p := range b.app.Roster {
			if p.Role != "member" || (u.Role == "commander" && p.GroupID != u.GroupID) {
				continue
			}
			status := attendance[p.ID]
			absent := status == "absent" || status == "confirmed_absent"
			if action == "attendance" {
				fmt.Fprintf(&report, "\n%s: %s", p.Name, attendanceLabel(status))
			}
			if open && (action == "attendance" || !absent) {
				next := map[string]string{"attendance": "person", "duty": "assign"}[action]
				keys.Rows = append(keys.Rows, []button{{p.Name, fmt.Sprintf("ui:%s:%s:%d", next, date, p.ID)}})
			}
		}
		if action == "duty" && open && e.Lesson.AssignmentType == "manual" {
			keys.Rows = append(keys.Rows, []button{{"Автовыбор", "ui:auto:" + date}})
		}
		keys.Rows = append(keys.Rows, []button{{"К занятию", "ui:day:" + date}, homeButton})
		return show(report.String(), keys, "")
	case canManage(u) && action == "person" && len(parts) == 4:
		id, _ := strconv.ParseInt(parts[3], 10, 64)
		allowed := slices.ContainsFunc(b.app.Roster, func(p User) bool {
			return p.ID == id && p.Role == "member" && (u.Role == "admin" || u.GroupID == p.GroupID)
		})
		if !allowed || !now.Before(w.Lock) || (e.Lesson.Status != "scheduled" && e.Lesson.Status != "in_progress") {
			return stale()
		}
		prefix := fmt.Sprintf("ui:set:%s:%d:", date, id)
		return show(b.userName(id)+" · "+dateLabel(w), &keyboard{Rows: [][]button{
			{{"Будет", prefix + "present"}, {"Не будет", prefix + "absent"}},
			{{"Подтвердить отсутствие", prefix + "confirmed_absent"}},
			{{"Зафиксировать присутствие", prefix + "forced_present"}},
			{{"К списку", "ui:attendance:" + date}, homeButton},
		}}, "")
	case canManage(u) && action == "set" && len(parts) == 5:
		id, _ := strconv.ParseInt(parts[3], 10, 64)
		opErr = svc.SetAttendance(ctx, w, u.ID, id, parts[4])
		result = "Посещаемость обновлена."
	case canManage(u) && action == "assign" && len(parts) == 4:
		id, _ := strconv.ParseInt(parts[3], 10, 64)
		opErr = svc.AssignManualDuty(ctx, w, u.ID, id)
		result = "Дежурный назначен."
	case canManage(u) && action == "auto" && len(parts) == 3:
		opErr = svc.RemoveManualDuty(ctx, w, u.ID)
		result = "Автовыбор включён."
	case u.Role == "admin" && action == "confirm" && len(parts) == 3 && now.Before(w.Start) && e.Lesson.Status == "scheduled":
		return show("Отменить занятие "+dateLabel(w)+"?", &keyboard{Rows: [][]button{{{"Да, отменить", "ui:cancel:" + date}, {"Назад", "ui:day:" + date}}}}, "")
	case u.Role == "admin" && action == "cancel" && len(parts) == 3:
		opErr = svc.CancelLesson(ctx, w, u.ID)
		result = "Занятие отменено."
	case u.Role == "admin" && action == "restore" && len(parts) == 3:
		opErr = svc.RestoreLesson(ctx, w, u.ID)
		result = "Занятие восстановлено."
	default:
		return stale()
	}
	if opErr != nil {
		if errors.Is(opErr, core.ErrForbidden) || errors.Is(opErr, core.ErrLessonState) || errors.Is(opErr, core.ErrAttendanceStatus) {
			return answer("Действие недоступно для этого занятия или пользователя.")
		}
		return errors.Join(opErr, answer("Не удалось выполнить действие. Повторите позже."))
	}
	if result != "" {
		fresh, err := b.schedule(ctx, b.now())
		if err != nil {
			return errors.Join(err, answer(result+" Расписание пока недоступно."))
		}
		i = slices.IndexFunc(fresh, func(v core.ScheduleEntry) bool { return v.Lesson.Date == date })
		if i < 0 {
			return answer(result)
		}
		e, entries = fresh[i], fresh
	}
	keys := &keyboard{}
	if u.Role == "member" && selfAttendanceOpen(e, u, now) && slices.ContainsFunc(attendanceTargets(entries, now), func(v core.ScheduleEntry) bool { return v.Lesson.Date == date }) {
		keys.Rows = append(keys.Rows, voteRow(w, "ui:"))
	}
	if canManage(u) && e.Lesson.Status != "cancelled" {
		row := []button{{"Посещаемость", "ui:attendance:" + date}}
		if now.Before(w.Lock) && (e.Lesson.Status == "scheduled" || e.Lesson.Status == "in_progress") {
			row = append(row, button{"Назначить дежурного", "ui:duty:" + date})
		}
		keys.Rows = append(keys.Rows, row)
	}
	if u.Role == "admin" && now.Before(w.Start) {
		switch e.Lesson.Status {
		case "cancelled":
			keys.Rows = append(keys.Rows, []button{{"Восстановить занятие", "ui:restore:" + date}})
		case "scheduled":
			keys.Rows = append(keys.Rows, []button{{"Отменить занятие", "ui:confirm:" + date}})
		}
	}
	keys.Rows = append(keys.Rows, back.Rows...)
	text := "Занятие\n\n" + b.scheduleLine(e)
	if result != "" {
		text = result + "\n\n" + text
	}
	return show(text, keys, result)
}

func attendanceLabel(status string) string {
	switch status {
	case "":
		return "нет ответа"
	case "absent":
		return "не будет"
	case "confirmed_absent":
		return "отсутствие подтверждено"
	case "forced_present":
		return "присутствие зафиксировано"
	default:
		return "будет"
	}
}
