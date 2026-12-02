package telegram

import (
	"context"
	"errors"
	"strings"
	"time"

	"dutybot/internal/core"
)

const attendanceVotePrefix = "vote:"
const personalVotePrefix = "personal_vote:"

// handleAttendanceVote only responds through the callback acknowledgement.
func (b *Bot) handleAttendanceVote(ctx context.Context, cb *callback, answer func(string) error) error {
	if cb.Message == nil || cb.From == nil || cb.From.ID <= 0 {
		return answer("Not authorized.")
	}
	prefix := attendanceVotePrefix
	if strings.HasPrefix(cb.Data, personalVotePrefix) {
		prefix = personalVotePrefix
		if _, ok := b.authorized(cb.Message, cb.From); !ok || (!b.app.TestMode && !b.app.PersonalMorning) {
			return answer("Not authorized.")
		}
	} else {
		chat := cb.Message.Chat
		isGroup := chat.Type == "group" || chat.Type == "supergroup"
		isTestPrivate := chat.Type == "private" && b.app.TestMode && cb.From.ID == chat.ID
		if b.app.ChatID == 0 || chat.ID != b.app.ChatID || (!isGroup && !isTestPrivate) {
			return answer("Not authorized.")
		}
	}
	u, ok := b.app.Users[cb.From.ID]
	if !ok || u.ID <= 0 {
		return answer("Not authorized.")
	}
	if u.Role != "member" {
		return answer("Attendance voting is for members only.")
	}

	const invalid = "This attendance button is no longer valid."
	const closed = "Attendance voting is closed for this lesson."
	payload, prefixed := strings.CutPrefix(cb.Data, prefix)
	choice, date, ok := strings.Cut(payload, ":")
	if !prefixed || !ok || (choice != "present" && choice != "absent") || len(date) != len(time.DateOnly) {
		return answer(invalid)
	}
	if _, err := time.Parse(time.DateOnly, date); err != nil {
		return answer(invalid)
	}
	if b.app.Calendar == nil || b.app.Service == nil {
		return answer("The schedule is temporarily unavailable.")
	}
	w, ok := b.app.Calendar.Window(date)
	if !ok || windowDate(w) != date {
		return answer(invalid)
	}
	remaining := w.Lock.Sub(b.now())
	if remaining <= 0 {
		return answer(closed)
	}
	// The general self-service methods can allow changes after lock. Limit the
	// vote transaction too, in case lesson locking wins while the vote waits.
	voteCtx, cancel := context.WithTimeout(ctx, remaining)
	defer cancel()
	var err error
	confirmation := "Marked present for " + date + "."
	if choice == "absent" {
		err = b.app.Service.MarkAbsent(voteCtx, w, u.ID)
		confirmation = "Marked absent for " + date + "."
	} else {
		err = b.app.Service.CancelAbsence(voteCtx, w, u.ID)
	}
	switch {
	case err == nil:
		return answer(confirmation)
	case ctx.Err() == nil && errors.Is(voteCtx.Err(), context.DeadlineExceeded):
		return answer(closed)
	case errors.Is(err, core.ErrForbidden):
		return answer("You are not allowed to change this attendance record.")
	case errors.Is(err, core.ErrLessonState), errors.Is(err, core.ErrLessonWindow), errors.Is(err, core.ErrTooEarly):
		return answer("Attendance cannot be changed for this lesson right now.")
	default:
		return errors.Join(err, answer("Could not change attendance. Try again later."))
	}
}
