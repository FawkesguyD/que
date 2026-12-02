package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dutybot/internal/core"
	"dutybot/internal/storage"
)

const fakeToken = "123:fake-telegram-secret"

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

type requestPayload struct {
	ThreadID *int64   `json:"message_thread_id"`
	Offset   int64    `json:"offset"`
	Timeout  int      `json:"timeout"`
	Allowed  []string `json:"allowed_updates"`
	ChatID   int64    `json:"chat_id"`
	Text     string   `json:"text"`
	Keys     keyboard `json:"reply_markup"`
	QueryID  string   `json:"callback_query_id"`
}

func readRequest(t *testing.T, r *http.Request) (string, requestPayload) {
	t.Helper()
	if r.Method != "POST" || r.URL.Scheme != "https" || r.URL.Host != "api.telegram.org" ||
		!strings.HasPrefix(r.URL.Path, "/bot"+fakeToken+"/") || r.Header.Get("Content-Type") != "application/json" {
		t.Fatal("unexpected Telegram request")
	}
	var p requestPayload
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		t.Fatal(err)
	}
	return strings.TrimPrefix(r.URL.Path, "/bot"+fakeToken+"/"), p
}

func TestCheckRetriesAndDoesNotExposeToken(t *testing.T) {
	b := New(fakeToken, App{})
	var delays []time.Duration
	b.wait = func(_ context.Context, d time.Duration) error { delays = append(delays, d); return nil }
	attempt := 0
	b.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		method, _ := readRequest(t, r)
		if method != "getMe" {
			t.Fatalf("method = %q", method)
		}
		attempt++
		switch attempt {
		case 1:
			return nil, errors.New("failed to reach " + r.URL.String())
		case 2:
			return response(429, `{"ok":false,"error_code":429,"parameters":{"retry_after":7}}`), nil
		case 3:
			return response(200, `{"ok":true,"result":{"id":123,"is_bot":true}}`), nil
		default:
			return response(401, `{"ok":false,"error_code":401,"description":"`+fakeToken+`"}`), nil
		}
	})
	if err := b.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(delays, []time.Duration{time.Second, 7 * time.Second}) {
		t.Fatalf("retry delays = %v", delays)
	}
	if err := b.Check(context.Background()); err == nil || strings.Contains(err.Error(), fakeToken) || attempt != 4 {
		t.Fatal("expected a terminal, sanitized authentication error")
	}
}

func TestRunPollingRetriesOffsetsAndAuthorization(t *testing.T) {
	b, _, _ := fixture()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var logs bytes.Buffer
	b.app.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	var delays []time.Duration
	b.wait = func(_ context.Context, d time.Duration) error { delays = append(delays, d); return nil }
	var offsets []int64
	var messages []requestPayload
	b.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		method, p := readRequest(t, r)
		switch method {
		case "sendMessage":
			messages = append(messages, p)
			return response(200, `{"ok":true,"result":{}}`), nil
		case "getUpdates":
		default:
			t.Fatalf("unexpected method %s", method)
		}
		if p.Timeout <= 0 || !slices.Equal(p.Allowed, []string{"message", "callback_query"}) {
			t.Fatalf("invalid poll parameters: %+v", p)
		}
		offsets = append(offsets, p.Offset)
		switch len(offsets) {
		case 1:
			return nil, errors.New("failed to reach " + r.URL.String())
		case 2:
			return response(502, `{"description":"`+fakeToken+`"}`), nil
		case 3:
			return response(200, `{"ok":true,"result":[
				{"update_id":10,"message":{"from":{"id":701},"chat":{"id":701,"type":"private"},"text":"/start"}},
				{"update_id":11,"message":{"from":{"id":999},"chat":{"id":999,"type":"private"},"text":"/start"}},
				{"update_id":12,"message":{"from":{"id":701},"chat":{"id":-123,"type":"group"},"text":"/start"}},
				{"update_id":13,"message":{"from":{"id":701},"chat":{"id":999,"type":"private"},"text":"/schedule"}}
			]}`), nil
		case 4:
			return response(500, `{}`), nil
		case 5:
			cancel()
			return nil, r.Context().Err()
		default:
			t.Fatal("unexpected poll")
			return nil, nil
		}
	})
	if err := b.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v", err)
	}
	if !slices.Equal(offsets, []int64{0, 0, 0, 14, 14}) ||
		!slices.Equal(delays, []time.Duration{time.Second, 2 * time.Second, time.Second}) {
		t.Fatalf("offsets = %v, retry delays = %v", offsets, delays)
	}
	if strings.Contains(logs.String(), fakeToken) {
		t.Fatal("token leaked to log")
	}
	if len(messages) != 1 || messages[0].ChatID != 701 || !strings.Contains(messages[0].Text, "Моё следующее дежурство\nПн 07.12") {
		t.Fatalf("unexpected private menu: %+v", messages)
	}
	var data []string
	for _, row := range messages[0].Keys.Rows {
		for _, key := range row {
			data = append(data, key.Data)
		}
	}
	if !slices.Equal(data, []string{"ui:calendar", "ui:queues", "ui:history", "ui:present:2026-12-07", "ui:absent:2026-12-07"}) {
		t.Fatalf("unexpected menu payloads: %v", data)
	}
}

func TestCallbacksValidateDateRoleAndInternalActor(t *testing.T) {
	b, repo, calendar := fixture()
	// A stale allowlist still cannot grant a mutation to a user absent from core's roster.
	b.app.Users[704] = User{ID: 44, Name: "Dee", Role: "member", GroupID: 1}
	ctx := context.Background()
	var answer string
	var schedule string
	b.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		method, p := readRequest(t, r)
		switch method {
		case "answerCallbackQuery":
			if p.QueryID != "query" {
				t.Fatal("wrong callback ID")
			}
			answer = p.Text
		case "sendMessage":
			schedule = p.Text
		default:
			t.Fatalf("unexpected method %q", method)
		}
		return response(200, `{"ok":true,"result":true}`), nil
	})
	click := func(id int64, data string) string {
		m := &message{}
		m.Chat.ID, m.Chat.Type = id, "private"
		answer = "not answered"
		if err := b.handle(ctx, update{Callback: &callback{ID: "query", From: &sender{ID: id}, Message: m, Data: data}}); err != nil {
			t.Fatal(err)
		}
		return answer
	}
	for _, tc := range []struct {
		id   int64
		data string
		want string
	}{
		{999, "absent:2026-12-07", "Not authorized"},
		{703, "absent:2026-12-07", "members only"},
		{704, "absent:2026-12-07", "not allowed"},
		{701, "absent:2026-12-07:42", "no longer valid"},
		{701, "absent:2026-02-31", "no longer valid"},
		{701, "absent:2026-12-03", "no longer valid"},
		{701, "absent:2026-12-10", "no longer valid"},
		{701, "cancel:2026-12-14", "no longer valid"},
	} {
		if got := click(tc.id, tc.data); !strings.Contains(got, tc.want) {
			t.Errorf("click %q: got %q; want %q", tc.data, got, tc.want)
		}
	}
	if repo.writes != 0 {
		t.Fatal("invalid callbacks changed attendance")
	}
	if got := click(701, "schedule:2026-12-07"); got != "" || !strings.Contains(schedule, "Ada") || !strings.Contains(schedule, "отменено") {
		t.Fatalf("schedule callback: answer %q, schedule %q", got, schedule)
	}
	if got := click(701, "absent:2026-12-07"); !strings.Contains(got, "Absence marked") || repo.attendance["2026-12-07"][41] != "absent" {
		t.Fatalf("absence not recorded for internal actor: %q, %+v", got, repo.attendance)
	}
	if got := click(701, "cancel:2026-12-07"); !strings.Contains(got, "Absence cancelled") || repo.attendance["2026-12-07"][41] != "present" {
		t.Fatalf("absence not cancelled: %q, %+v", got, repo.attendance)
	}
	// Later the first lesson is current; the upcoming cancelled lesson is skipped.
	b.now = func() time.Time { return calendar[1].Start.Add(time.Minute) }
	if got := click(701, "absent:2026-12-14"); !strings.Contains(got, "Absence marked") || repo.attendance["2026-12-14"][41] != "absent" {
		t.Fatalf("next noncancelled lesson was not accepted: %q", got)
	}
	b.now = func() time.Time { return calendar[1].End }
	if got := click(701, "cancel:2026-12-07"); !strings.Contains(got, "no longer valid") || repo.writes != 3 {
		t.Fatalf("expired button was not rejected: %q, writes = %d", got, repo.writes)
	}
}

func TestAttendanceButtonsRefreshSQLiteSchedule(t *testing.T) {
	ctx := context.Background()
	b, _, _ := fixture()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "bot.db"))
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
	var sent requestPayload
	b.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		method, payload := readRequest(t, r)
		if method == "sendMessage" {
			sent = payload
		}
		return response(200, `{"ok":true,"result":true}`), nil
	})
	user := &sender{ID: 701}
	m := &message{From: user, Text: "/start"}
	m.Chat.ID, m.Chat.Type = user.ID, "private"
	if err := b.handle(ctx, update{Message: m}); err != nil {
		t.Fatal(err)
	}
	if len(sent.Keys.Rows) != 3 || len(sent.Keys.Rows[2]) != 2 {
		t.Fatalf("unexpected start menu: %+v", sent.Keys)
	}
	keys := []button{sent.Keys.Rows[2][1], sent.Keys.Rows[2][0]}
	for i, want := range []string{"Пн 07.12 · Ben", "Пн 07.12 · Ada"} {
		sent = requestPayload{}
		if err := b.handle(ctx, update{Callback: &callback{ID: "test", From: user, Message: m, Data: keys[i].Data}}); err != nil {
			t.Fatal(err)
		}
		if sent.ChatID != user.ID || !strings.Contains(sent.Text, want) {
			t.Fatalf("callback %s did not refresh the schedule: %q, want %q", keys[i].Data, sent.Text, want)
		}
	}
}

func TestSendRetriesRateLimitButNotAmbiguousFailure(t *testing.T) {
	b := New(fakeToken, App{})
	var delays []time.Duration
	b.wait = func(_ context.Context, d time.Duration) error {
		delays = append(delays, d)
		return nil
	}
	attempt := 0
	b.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		method, p := readRequest(t, r)
		if method != "sendMessage" || p.ChatID != 701 || p.Text != "test" {
			t.Fatal("unexpected message request")
		}
		attempt++
		if attempt == 1 {
			resp := response(429, `{"ok":false,"error_code":429}`)
			resp.Header.Set("Retry-After", "4")
			return resp, nil
		}
		return nil, errors.New("connection dropped: " + r.URL.String())
	})
	err := b.send(context.Background(), 701, "test", nil)
	if err == nil || strings.Contains(err.Error(), fakeToken) || attempt != 2 || !slices.Equal(delays, []time.Duration{4 * time.Second}) {
		t.Fatal("expected one rate-limit retry followed by a sanitized error without replay")
	}
}

func TestNotifyUsesConfiguredChatAndInternalNames(t *testing.T) {
	b, repo, calendar := fixture()
	repo.attendance["2026-12-07"] = core.Attendance{41: "confirmed_absent"}
	var reports []string
	b.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		method, p := readRequest(t, r)
		if method != "sendMessage" || p.ChatID != -123 {
			t.Fatalf("unexpected report destination: %s %+v", method, p)
		}
		if len(reports) == 0 {
			want := []button{{"Буду", "vote:present:2026-12-07"}, {"Не буду", "vote:absent:2026-12-07"}}
			if len(p.Keys.Rows) != 1 || !slices.Equal(p.Keys.Rows[0], want) {
				t.Fatalf("unexpected morning keyboard: %+v", p.Keys)
			}
		} else if len(p.Keys.Rows) != 0 {
			t.Fatalf("unexpected attendance report keyboard: %+v", p.Keys)
		}
		reports = append(reports, p.Text)
		return response(200, `{"ok":true,"result":{}}`), nil
	})
	ctx := context.Background()
	for _, kind := range []string{"morning_notification", "attendance_notification"} {
		if err := b.Notify(ctx, calendar[1], kind); err != nil {
			t.Fatal(err)
		}
		if err := b.Notify(ctx, calendar[2], kind); err != nil {
			t.Fatal(err)
		}
	}
	if len(reports) != 2 {
		t.Fatalf("reports = %v", reports)
	}
	for i, want := range [][]string{
		{"Утренний опрос · Пн 07.12", "Всего: 2 · Отсутствуют: 1\nНе ответили: 1", "Дежурный: Ben (гр. 1)", "Не будут\nГруппа 1: Ada", "Ждём ответ\nГруппа 1: Ben", "Далее: Пн 14.12"},
		{"Посещаемость · Пн 07.12", "Всего: 2 · Отсутствуют: 1\nНе ответили: 1", "Не будут\nГруппа 1: Ada", "Ждём ответ\nГруппа 1: Ben"},
	} {
		if strings.Contains(reports[i], "2026-") || strings.Contains(reports[i], "08:30") {
			t.Errorf("report %d contains a full date or lesson time: %s", i, reports[i])
		}
		for _, part := range want {
			if !strings.Contains(reports[i], part) {
				t.Errorf("report %d missing %q: %s", i, part, reports[i])
			}
		}
	}
}

func TestMorningPersonalDeliveryUsesRoleAndPrivateChat(t *testing.T) {
	b, _, calendar := fixture()
	b.app.PersonalMorning = true
	b.app.ThreadID = 42
	b.app.Users[705] = User{ID: 45, Role: "admin"}
	b.app.Roster = append(b.app.Roster, User{ID: 46, Name: "Eve", Role: "member", GroupID: 2})
	messages := map[int64]requestPayload{}
	b.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		method, p := readRequest(t, r)
		if method != "sendMessage" {
			t.Fatalf("unexpected method %s", method)
		}
		messages[p.ChatID] = p
		return response(200, `{"ok":true,"result":{}}`), nil
	})
	if err := b.Notify(context.Background(), calendar[1], "morning"); err != nil {
		t.Fatal(err)
	}
	if p := messages[-123]; p.ThreadID == nil || *p.ThreadID != 42 || !strings.Contains(p.Text, "Eve") {
		t.Fatalf("missing shared alert in topic: %+v", p)
	}
	if p := messages[701]; p.ThreadID != nil || !strings.Contains(p.Text, "Ваш ответ: нет ответа") || strings.Contains(p.Text, "Eve") || !hasMenuButton(p.Keys, "personal_vote:absent:2026-12-07") {
		t.Fatalf("unexpected member alert: %+v", p)
	}
	if p := messages[703]; p.ThreadID != nil || !strings.Contains(p.Text, "Группа 1") || strings.Contains(p.Text, "Eve") || len(p.Keys.Rows) != 0 {
		t.Fatalf("unexpected commander alert: %+v", p)
	}
	if p := messages[705]; p.ThreadID != nil || !strings.Contains(p.Text, "Следующее: Пн 14.12") || !strings.Contains(p.Text, "Посещаемость · Пн 07.12") || !strings.Contains(p.Text, "Гр. 1: отсутствуют 0 из 2") || strings.Contains(p.Text, "Посещаемость · Пн 14.12") || !hasMenuButton(p.Keys, "ui:skip_duty:2026-12-07:41") {
		t.Fatalf("unexpected admin alert: %+v", p)
	}
}

type testCalendar []core.LessonWindow

func (c testCalendar) Windows(time.Time) []core.LessonWindow { return c }

func (c testCalendar) Window(date string) (core.LessonWindow, bool) {
	for _, w := range c {
		if windowDate(w) == date {
			return w, true
		}
	}
	return core.LessonWindow{}, false
}

type testRepo struct {
	core.LessonTx // methods not exercised by Telegram
	attendance    map[string]core.Attendance
	lessons       map[string]core.Lesson
	queues        core.QueueState
	writes        int
	history       []core.HistoryEntry
}

func (r *testRepo) DutyHistory(context.Context, core.HistoryFilter) (core.HistoryResult, error) {
	return core.HistoryResult{Entries: r.history}, nil
}

func (*testRepo) RecentAudit(context.Context, int64) ([]core.AuditEntry, error) { return nil, nil }

func (r *testRepo) WithLessonTx(_ context.Context, f func(core.LessonTx) error) error { return f(r) }
func (*testRepo) Actor(_ context.Context, id int64) (core.RosterPerson, error) {
	switch id {
	case 41, 42:
		return core.RosterPerson{ID: id, Role: "member", GroupID: 1}, nil
	case 43:
		return core.RosterPerson{ID: id, Role: "commander", GroupID: 1}, nil
	case 45:
		return core.RosterPerson{ID: id, Role: "admin"}, nil
	case 46:
		return core.RosterPerson{ID: id, Role: "member", GroupID: 2}, nil
	default:
		return core.RosterPerson{}, core.ErrForbidden
	}
}

func (r *testRepo) Queues(context.Context) (core.QueueState, error) {
	return r.queues, nil
}

func (r *testRepo) Lesson(_ context.Context, date string) (core.Lesson, error) {
	if lesson, ok := r.lessons[date]; ok {
		return lesson, nil
	}
	status := "scheduled"
	if date == "2026-12-10" {
		status = "cancelled"
	}
	return core.Lesson{Date: date, Status: status}, nil
}

func (r *testRepo) Attendance(_ context.Context, date string) (core.Attendance, error) {
	return r.attendance[date], nil
}

func (r *testRepo) SaveAttendance(_ context.Context, date string, id int64, status string) error {
	if r.attendance[date] == nil {
		r.attendance[date] = make(core.Attendance)
	}
	r.attendance[date][id] = status
	r.writes++
	return nil
}

func (r *testRepo) SaveLesson(_ context.Context, lesson core.Lesson) error {
	r.lessons[lesson.Date] = lesson
	return nil
}
func (*testRepo) Audit(context.Context, string, string, string, string, string) error {
	return nil
}

func fixture() (*Bot, *testRepo, testCalendar) {
	var calendar testCalendar
	for _, d := range []int{3, 7, 10, 14} {
		start := time.Date(2026, 12, d, 8, 30, 0, 0, time.FixedZone("lesson", 3*3600))
		calendar = append(calendar, core.LessonWindow{Start: start, Lock: start.Add(30 * time.Minute), End: start.Add(5 * time.Hour)})
	}
	repo := &testRepo{
		attendance: make(map[string]core.Attendance),
		lessons:    make(map[string]core.Lesson),
		queues:     core.QueueState{{GroupID: 1, Members: []int64{41, 42}}},
	}
	app := App{
		Users: map[int64]User{
			701: {ID: 41, Name: "Ada", Role: "member", GroupID: 1},
			702: {ID: 42, Name: "Ben", Role: "member", GroupID: 1},
			703: {ID: 43, Name: "Cam", Role: "commander", GroupID: 1},
		},
		Calendar: calendar,
		ChatID:   -123,
	}
	app.Service = core.NewService(repo, func() time.Time { return calendar[1].Start.Add(-time.Hour) })
	b := New(fakeToken, app)
	b.now = func() time.Time { return calendar[1].Start.Add(-time.Hour) }
	return b, repo, calendar
}
