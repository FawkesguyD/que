package telegram

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"dutybot/internal/core"
)

type limitedTestCalendar struct{ testCalendar }

func (c limitedTestCalendar) Windows(time.Time) []core.LessonWindow { return c.testCalendar[:3] }

func TestManagementCommands(t *testing.T) {
	b, repo, calendar := fixture()
	b.app.Calendar = limitedTestCalendar{calendar}
	b.app.Service = core.NewService(repo, func() time.Time { return b.now() })
	b.app.Users[705] = User{ID: 45, Role: "admin"}
	b.app.Users[706] = User{ID: 46, Name: "Eve", Role: "member", GroupID: 2}
	b.app.Roster = append(b.app.Roster, b.app.Users[706])
	b.app.Users[701] = User{ID: 41, Name: "Ada", Role: "admin"} // Stale role; core still sees a member.
	repo.queues = append(repo.queues, core.GroupQueue{GroupID: 2, Members: []int64{46}})
	const date = "2026-12-07"
	repo.attendance[date] = core.Attendance{41: "absent", 46: "forced_present"}

	var replies []requestPayload
	b.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		method, p := readRequest(t, r)
		if method != "sendMessage" {
			t.Fatalf("unexpected method %s", method)
		}
		replies = append(replies, p)
		return response(200, `{"ok":true,"result":{}}`), nil
	})
	run := func(actor, chat int64, chatType, command string) {
		t.Helper()
		replies = nil
		m := &message{From: &sender{ID: actor}, Text: command}
		m.Chat.ID, m.Chat.Type = chat, chatType
		if err := b.handle(context.Background(), update{Message: m}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(actor int64, command, want string) string {
		t.Helper()
		run(actor, actor, "private", command)
		if len(replies) != 1 || replies[0].ChatID != actor || !strings.Contains(replies[0].Text, want) {
			t.Fatalf("%q as %d: replies = %+v, want %q", command, actor, replies, want)
		}
		return replies[0].Text
	}

	for _, command := range []string{"/attendance " + date, "/cancel_lesson " + date} {
		run(705, -123, "group", command)
		if len(replies) != 0 || len(repo.lessons) != 0 {
			t.Fatal("group command was processed")
		}
	}
	check(703, "/menu", "Дежурства")
	check(705, "/menu", "Дежурства")
	check(701, "/attendance "+date, "not allowed")
	check(701, "/cancel_lesson "+date, "not allowed")
	if text := check(703, "/attendance "+date, "41 | Ada: absent"); strings.Contains(text, "Eve") {
		t.Fatal("commander received another group's attendance")
	}
	check(705, "/attendance "+date, "46 | Eve: forced_present")
	check(705, "/cancel_lesson 2026-12-14", "within the planning horizon")
	check(705, "/restore_lesson 2026-02-31", "Usage:")
	check(703, "/attendance "+date+" 46 present", "not allowed")
	check(703, "/attendance "+date+" 41 unknown", "Invalid attendance status")
	check(703, "/duty "+date+" 0", "positive internal member ID")
	if repo.writes != 0 || len(repo.lessons) != 0 {
		t.Fatal("rejected commands changed state")
	}

	check(703, "/attendance "+date+" 41 present", "41 on "+date+": present")
	check(703, "/duty "+date+" 41", "Manual duty assigned")
	if l := repo.lessons[date]; l.AssignmentType != "manual" || l.Duty == nil || l.Duty.UserID != 41 {
		t.Fatalf("manual duty was not recorded: %+v", l)
	}
	check(705, "/duty "+date+" 46", "Manual duty assigned")
	check(703, "/duty "+date+" auto", "not allowed")
	check(705, "/duty "+date+" auto", "Automatic duty selection")
	if l := repo.lessons[date]; l.AssignmentType != "" || l.Duty != nil {
		t.Fatalf("manual duty was not cleared: %+v", l)
	}
	check(703, "/cancel_lesson "+date, "not allowed")
	check(705, "/cancel_lesson "+date, "Lesson cancelled")
	if repo.lessons[date].Status != "cancelled" {
		t.Fatal("lesson was not cancelled")
	}
	check(705, "/restore_lesson "+date, "Lesson restored")
	if repo.lessons[date].Status != "scheduled" || repo.attendance[date][41] != "present" {
		t.Fatal("restoring the lesson did not preserve attendance")
	}
	b.now = func() time.Time { return calendar[1].Lock }
	check(703, "/attendance "+date+" 41 absent", "not available")
	check(705, "/cancel_lesson "+date, "not available")
}
