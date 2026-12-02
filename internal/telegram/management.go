package telegram

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"dutybot/internal/core"
)

const (
	attendanceUsage    = "/attendance YYYY-MM-DD [member_id status]"
	dutyUsage          = "/duty YYYY-MM-DD member_id|auto"
	cancelLessonUsage  = "/cancel_lesson YYYY-MM-DD"
	restoreLessonUsage = "/restore_lesson YYYY-MM-DD"
	attendanceStatuses = "Status: present, absent, confirmed_absent, or forced_present."
)

func (b *Bot) handleManagement(ctx context.Context, chatID, actor int64, fields []string) error {
	reply := func(text string) error { return b.send(ctx, chatID, text, nil) }
	cmd := fields[0]
	var usage string
	var validArgs bool
	switch cmd {
	case "/attendance":
		usage = attendanceUsage + "\n" + attendanceStatuses
		validArgs = len(fields) == 2 || len(fields) == 4
	case "/duty":
		usage = dutyUsage
		validArgs = len(fields) == 3
	case "/cancel_lesson":
		usage = cancelLessonUsage
		validArgs = len(fields) == 2
	case "/restore_lesson":
		usage = restoreLessonUsage
		validArgs = len(fields) == 2
	}
	if !validArgs {
		return reply("Usage: " + usage)
	}
	date := fields[1]
	if _, err := time.Parse(time.DateOnly, date); err != nil {
		return reply("Usage: " + usage)
	}
	var member int64
	if len(fields) > 2 && !(cmd == "/duty" && fields[2] == "auto") {
		var err error
		member, err = strconv.ParseInt(fields[2], 10, 64)
		if err != nil || member <= 0 {
			return reply("Use a positive internal member ID. Usage: " + usage)
		}
	}
	if b.app.Calendar == nil || b.app.Service == nil {
		return reply("The schedule is temporarily unavailable.")
	}
	w, ok := b.app.Calendar.Window(date)
	if !ok || windowDate(w) != date || !slices.ContainsFunc(b.app.Calendar.Windows(b.now()), func(candidate core.LessonWindow) bool {
		return sameWindow(candidate, w)
	}) {
		return reply("No lesson on " + date + " within the planning horizon.")
	}

	// The core service enforces role, group scope, and lesson state.
	svc := b.app.Service
	var result string
	var err error
	switch cmd {
	case "/attendance":
		if len(fields) == 2 {
			var attendance core.Attendance
			attendance, err = svc.ScopedAttendanceForLesson(ctx, w, actor)
			if err == nil {
				result = b.attendanceText(date, attendance)
			}
		} else {
			err = svc.SetAttendance(ctx, w, actor, member, fields[3])
			result = fmt.Sprintf("Attendance for member #%d on %s: %s.", member, date, fields[3])
		}
	case "/duty":
		if member == 0 {
			err = svc.RemoveManualDuty(ctx, w, actor)
			result = "Automatic duty selection enabled for " + date + "."
		} else {
			err = svc.AssignManualDuty(ctx, w, actor, member)
			result = fmt.Sprintf("Manual duty assigned to member #%d for %s.", member, date)
		}
	case "/cancel_lesson":
		err = svc.CancelLesson(ctx, w, actor)
		result = "Lesson cancelled for " + date + "."
	case "/restore_lesson":
		err = svc.RestoreLesson(ctx, w, actor)
		result = "Lesson restored for " + date + "."
	}
	switch {
	case err == nil:
		return reply(result)
	case errors.Is(err, core.ErrForbidden):
		return reply("You are not allowed to perform this operation.")
	case errors.Is(err, core.ErrAttendanceStatus):
		return reply("Invalid attendance status. " + attendanceStatuses)
	case errors.Is(err, core.ErrLessonState), errors.Is(err, core.ErrLessonWindow):
		if cmd == "/duty" && member != 0 {
			return reply("Cannot assign duty: the lesson must be open before lock and the member must be present and in the queue.")
		}
		return reply("This operation is not available for the lesson right now.")
	default:
		return errors.Join(err, reply("Could not complete the operation. Try again later."))
	}
}

func (b *Bot) attendanceText(date string, attendance core.Attendance) string {
	var text strings.Builder
	text.WriteString("Attendance for " + date + " (unlisted members are present by default)")
	if len(attendance) == 0 {
		text.WriteString("\nNo attendance records in your scope.")
	}
	for _, id := range slices.Sorted(maps.Keys(attendance)) {
		fmt.Fprintf(&text, "\n%d | %s: %s", id, b.userName(id), attendance[id])
	}
	return text.String()
}
