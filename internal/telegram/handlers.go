package telegram

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"dutybot/internal/core"
)

type update struct {
	ID       int64     `json:"update_id"`
	Message  *message  `json:"message"`
	Callback *callback `json:"callback_query"`
}

type sender struct {
	ID int64 `json:"id"`
}

type message struct {
	ID   int64   `json:"message_id"`
	From *sender `json:"from"`
	Chat struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
	} `json:"chat"`
	Text string `json:"text"`
}

type callback struct {
	ID      string   `json:"id"`
	From    *sender  `json:"from"`
	Message *message `json:"message"`
	Data    string   `json:"data"`
}

type button struct {
	Text string `json:"text"`
	Data string `json:"callback_data"`
}

type keyboard struct {
	Rows [][]button `json:"inline_keyboard"`
}

func (b *Bot) authorized(m *message, from *sender) (User, bool) {
	if m == nil || from == nil || from.ID <= 0 || m.Chat.Type != "private" || m.Chat.ID != from.ID {
		return User{}, false
	}
	u, ok := b.app.Users[from.ID]
	return u, ok && u.ID > 0
}

func (b *Bot) handle(ctx context.Context, up update) error {
	if up.Callback != nil {
		return b.handleCallback(ctx, up.Callback)
	}
	m := up.Message
	if m == nil {
		return nil
	}
	u, ok := b.authorized(m, m.From)
	if !ok {
		return nil
	}
	fields := strings.Fields(m.Text)
	if len(fields) == 0 {
		return nil
	}
	switch fields[0] {
	case "/queues", "/history", "/audit":
		return b.handleQuery(ctx, m.Chat.ID, u.ID, fields)
	case "/attendance", "/duty", "/cancel_lesson", "/restore_lesson":
		return b.handleManagement(ctx, m.Chat.ID, u.ID, fields)
	case "/start", "/menu", "/schedule":
	default:
		return nil
	}
	now := b.now()
	entries, err := b.schedule(ctx, now)
	if err != nil {
		return errors.Join(err, b.send(ctx, m.Chat.ID, "The schedule is temporarily unavailable.", nil))
	}
	if fields[0] == "/schedule" {
		return b.send(ctx, m.Chat.ID, b.scheduleText(entries), calendarKeys(entries))
	}
	text, keys := b.home(ctx, u, entries, now)
	return b.send(ctx, m.Chat.ID, text, keys)
}

func (b *Bot) handleCallback(ctx context.Context, cb *callback) error {
	if cb.ID == "" {
		return nil
	}
	answer := func(text string) error {
		return b.request(ctx, "answerCallbackQuery", struct {
			ID   string `json:"callback_query_id"`
			Text string `json:"text,omitempty"`
		}{cb.ID, text}, nil)
	}
	if strings.HasPrefix(cb.Data, attendanceVotePrefix) || strings.HasPrefix(cb.Data, personalVotePrefix) {
		return b.handleAttendanceVote(ctx, cb, answer)
	}
	u, ok := b.authorized(cb.Message, cb.From)
	if !ok {
		return answer("Not authorized.")
	}
	if strings.HasPrefix(cb.Data, "ui:") {
		return b.navigate(ctx, cb, u, answer)
	}
	action, date, ok := strings.Cut(cb.Data, ":")
	const stale = "This button is no longer valid. Open /start for a fresh menu."
	if !ok || len(date) != len(time.DateOnly) || (action != "schedule" && action != "absent" && action != "cancel") {
		return answer(stale)
	}
	if _, err := time.Parse(time.DateOnly, date); err != nil {
		return answer(stale)
	}
	if action != "schedule" && u.Role != "member" {
		return answer("This action is for members only.")
	}
	if b.app.Calendar == nil || b.app.Service == nil {
		return answer("The schedule is temporarily unavailable.")
	}
	w, ok := b.app.Calendar.Window(date)
	now := b.now()
	if !ok || windowDate(w) != date || !now.Before(w.End) {
		return answer(stale)
	}
	entries, err := b.schedule(ctx, now)
	if err != nil {
		return errors.Join(err, answer("The schedule is temporarily unavailable."))
	}
	if action == "schedule" {
		if len(entries) == 0 || !sameWindow(entries[0].Window, w) {
			return answer(stale)
		}
		return errors.Join(answer(""), b.send(ctx, cb.Message.Chat.ID, b.scheduleText(entries), nil))
	}
	if !slices.ContainsFunc(attendanceTargets(entries, now), func(e core.ScheduleEntry) bool {
		return sameWindow(e.Window, w)
	}) {
		return answer(stale)
	}
	confirmation := "Absence marked for " + date + "."
	if action == "absent" {
		err = b.app.Service.MarkAbsent(ctx, w, u.ID)
	} else {
		err = b.app.Service.CancelAbsence(ctx, w, u.ID)
		confirmation = "Absence cancelled for " + date + "."
	}
	switch {
	case err == nil:
		ackErr := answer(confirmation)
		updated, err := b.schedule(ctx, b.now())
		if err != nil {
			return errors.Join(ackErr, err, b.send(ctx, cb.Message.Chat.ID, confirmation+" The schedule is temporarily unavailable.", nil))
		}
		return errors.Join(ackErr, b.send(ctx, cb.Message.Chat.ID, confirmation+"\n\n"+b.scheduleText(updated), nil))
	case errors.Is(err, core.ErrForbidden):
		return answer("You are not allowed to change this attendance record.")
	case errors.Is(err, core.ErrLessonState), errors.Is(err, core.ErrLessonWindow), errors.Is(err, core.ErrTooEarly):
		return answer("Attendance cannot be changed for this lesson right now.")
	default:
		return errors.Join(err, answer("Could not change attendance. Try again later."))
	}
}

func windowDate(w core.LessonWindow) string { return w.Start.Format(time.DateOnly) }

func sameWindow(a, b core.LessonWindow) bool {
	return windowDate(a) == windowDate(b) && a.Start.Equal(b.Start) && a.Lock.Equal(b.Lock) && a.End.Equal(b.End)
}

func (b *Bot) schedule(ctx context.Context, now time.Time) ([]core.ScheduleEntry, error) {
	if b.app.Calendar == nil || b.app.Service == nil {
		return nil, errors.New("telegram: calendar and service are required")
	}
	var windows []core.LessonWindow
	for _, w := range b.app.Calendar.Windows(now) {
		if now.Before(w.End) {
			windows = append(windows, w)
		}
	}
	if len(windows) == 0 {
		return nil, nil
	}
	slices.SortFunc(windows, compareWindows)
	return b.app.Service.GetSchedule(ctx, windows)
}

func compareWindows(a, b core.LessonWindow) int { return a.Start.Compare(b.Start) }

func attendanceTargets(entries []core.ScheduleEntry, now time.Time) []core.ScheduleEntry {
	var targets []core.ScheduleEntry
	for _, entry := range entries {
		if entry.Lesson.Status == "cancelled" || entry.Lesson.Status == "completed" || !now.Before(entry.Window.End) {
			continue
		}
		targets = append(targets, entry)
		if now.Before(entry.Window.Start) {
			break
		}
	}
	return targets
}

func (b *Bot) scheduleText(entries []core.ScheduleEntry) string {
	if len(entries) == 0 {
		return "Нет ближайших занятий."
	}
	var text strings.Builder
	text.WriteString("Расписание\n")
	for _, entry := range entries {
		text.WriteByte('\n')
		text.WriteString(b.scheduleLine(entry))
	}
	return text.String()
}

func (b *Bot) scheduleLine(entry core.ScheduleEntry) string {
	label := dateLabel(entry.Window)
	if entry.Lesson.Status == "cancelled" {
		return label + " · отменено"
	}
	return label + " · " + b.dutyName(entry.Lesson.Duty)
}

func (b *Bot) dutyName(duty *core.Duty) string {
	if duty == nil {
		return "не назначен"
	}
	return fmt.Sprintf("%s (гр. %d)", b.userName(duty.UserID), duty.GroupID)
}

func (b *Bot) userName(id int64) string {
	for _, u := range b.app.Roster {
		if u.ID == id && u.Name != "" {
			return u.Name
		}
	}
	return fmt.Sprintf("User #%d", id)
}

func (b *Bot) send(ctx context.Context, chatID int64, text string, keys *keyboard) error {
	return b.sendTo(ctx, chatID, 0, text, keys)
}

func (b *Bot) sendTo(ctx context.Context, chatID, threadID int64, text string, keys *keyboard) error {
	const maxRunes = 2000 // Within Telegram's limit even for supplementary characters.
	for rest := []rune(text); len(rest) > 0; {
		n := min(len(rest), maxRunes)
		params := struct {
			ChatID   int64     `json:"chat_id"`
			ThreadID int64     `json:"message_thread_id,omitempty"`
			Text     string    `json:"text"`
			Keys     *keyboard `json:"reply_markup,omitempty"`
		}{ChatID: chatID, ThreadID: threadID, Text: string(rest[:n])}
		rest = rest[n:]
		if len(rest) == 0 {
			params.Keys = keys
		}
		if err := b.request(ctx, "sendMessage", params, nil); err != nil {
			return err
		}
	}
	return nil
}
