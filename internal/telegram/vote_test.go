package telegram

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dutybot/internal/core"
	"dutybot/internal/storage"
)

func clickAttendanceVote(t *testing.T, b *Bot, chatType string, chatID, voter int64, data string) string {
	t.Helper()
	var acknowledgements []string
	b.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		method, p := readRequest(t, r)
		if method != "answerCallbackQuery" || p.QueryID != "vote-query" {
			t.Fatalf("unexpected callback output: %s %+v", method, p)
		}
		acknowledgements = append(acknowledgements, p.Text)
		return response(200, `{"ok":true,"result":true}`), nil
	})
	m := &message{}
	m.Chat.ID, m.Chat.Type = chatID, chatType
	cb := &callback{ID: "vote-query", Message: m, From: &sender{ID: voter}, Data: data}
	if err := b.handle(context.Background(), update{Callback: cb}); err != nil {
		t.Fatal(err)
	}
	if len(acknowledgements) != 1 {
		t.Fatalf("expected one callback acknowledgement, got %v", acknowledgements)
	}
	return acknowledgements[0]
}

func TestAttendanceVotePersistsOwnVoteByLessonDate(t *testing.T) {
	ctx := context.Background()
	b, _, calendar := fixture()
	path := filepath.Join(t.TempDir(), "votes.db")
	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := storage.SyncRoster(ctx, db, core.Roster{Groups: []int64{1}, People: []core.RosterPerson{
		{ID: 41, Name: "Ada", Username: "ada", Role: "member", GroupID: 1},
		{ID: 42, Name: "Ben", Username: "ben", Role: "member", GroupID: 1},
	}}); err != nil {
		t.Fatal(err)
	}
	b.app.Service = core.NewService(storage.NewLessonRepository(db), b.now)
	if err := b.app.Service.MarkAbsent(ctx, calendar[1], 42); err != nil {
		t.Fatal(err)
	}
	if err := b.app.Service.MarkAbsent(ctx, calendar[3], 41); err != nil {
		t.Fatal(err)
	}
	if got := clickAttendanceVote(t, b, "group", -123, 701, "vote:absent:2026-12-07"); got != "Marked absent for 2026-12-07." {
		t.Fatalf("absent acknowledgement = %q", got)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	b.app.Service = core.NewService(storage.NewLessonRepository(reopened), b.now)
	check := func(w core.LessonWindow, member int64, want string) {
		t.Helper()
		a, err := b.app.Service.AttendanceForLesson(ctx, w)
		if err != nil || a[member] != want {
			t.Fatalf("attendance for %s, member %d = %v, %v; want %q", windowDate(w), member, a, err, want)
		}
	}
	check(calendar[1], 41, "absent")
	check(calendar[1], 701, "")
	if got := clickAttendanceVote(t, b, "supergroup", -123, 701, "vote:present:2026-12-07"); got != "Marked present for 2026-12-07." {
		t.Fatalf("present acknowledgement = %q", got)
	}
	check(calendar[1], 41, "present")
	check(calendar[1], 42, "absent")
	check(calendar[3], 41, "absent")
}

func TestAttendanceVoteRejectsInvalidCallbacks(t *testing.T) {
	b, repo, calendar := fixture()
	b.app.Users[704] = User{ID: 44, Role: "member"} // Not an active core member.
	repo.lessons[windowDate(calendar[3])] = core.Lesson{Date: windowDate(calendar[3]), Status: "completed"}
	for _, tc := range []struct {
		name, chatType string
		chatID, voter  int64
		data, want     string
	}{
		{"wrong group", "group", -999, 701, "vote:absent:2026-12-07", "Not authorized"},
		{"channel", "channel", -123, 701, "vote:absent:2026-12-07", "Not authorized"},
		{"production private", "private", 701, 701, "vote:absent:2026-12-07", "Not authorized"},
		{"unknown voter", "group", -123, 999, "vote:absent:2026-12-07", "Not authorized"},
		{"commander", "group", -123, 703, "vote:absent:2026-12-07", "members only"},
		{"inactive member", "group", -123, 704, "vote:absent:2026-12-07", "not allowed"},
		{"wrong choice", "group", -123, 701, "vote:maybe:2026-12-07", "no longer valid"},
		{"injected member", "group", -123, 701, "vote:absent:2026-12-07:42", "no longer valid"},
		{"bad date", "group", -123, 701, "vote:absent:2026-02-31", "no longer valid"},
		{"no lesson", "group", -123, 701, "vote:absent:2026-12-08", "no longer valid"},
		{"cancelled", "group", -123, 701, "vote:absent:2026-12-10", "cannot be changed"},
		{"completed", "group", -123, 701, "vote:absent:2026-12-14", "cannot be changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := clickAttendanceVote(t, b, tc.chatType, tc.chatID, tc.voter, tc.data); !strings.Contains(got, tc.want) {
				t.Fatalf("acknowledgement = %q; want %q", got, tc.want)
			}
		})
	}
	if repo.writes != 0 {
		t.Fatalf("rejected votes wrote attendance %d times", repo.writes)
	}
}

func TestAttendanceVotePrivateTestRecipientAndLockCutoff(t *testing.T) {
	b, repo, calendar := fixture()
	b.app.ChatID = 701
	const absent = "vote:absent:2026-12-07"
	const present = "vote:present:2026-12-07"
	if got := clickAttendanceVote(t, b, "private", 701, 701, absent); got != "Not authorized." {
		t.Fatalf("production private acknowledgement = %q", got)
	}
	b.app.TestMode = true
	if got := clickAttendanceVote(t, b, "private", 701, 702, absent); got != "Not authorized." {
		t.Fatalf("wrong test voter acknowledgement = %q", got)
	}
	b.now = func() time.Time { return calendar[1].Lock.Add(-time.Minute) }
	if got := clickAttendanceVote(t, b, "private", 701, 701, absent); got != "Marked absent for 2026-12-07." {
		t.Fatalf("test voter acknowledgement = %q", got)
	}
	// This member is not the frozen assignee, so core's regular self-service
	// path could still allow a change while the lesson is locked.
	date := windowDate(calendar[1])
	repo.lessons[date] = core.Lesson{Date: date, Status: "locked", Duty: &core.Duty{UserID: 42, GroupID: 1}}
	for _, now := range []time.Time{calendar[1].Lock, calendar[1].Lock.Add(time.Minute)} {
		b.now = func() time.Time { return now }
		if got := clickAttendanceVote(t, b, "private", 701, 701, present); !strings.Contains(got, "voting is closed") {
			t.Fatalf("at %s, acknowledgement = %q", now, got)
		}
	}
	if repo.writes != 1 || repo.attendance[date][41] != "absent" {
		t.Fatalf("rejected callbacks changed the vote: %v", repo.attendance)
	}
}
