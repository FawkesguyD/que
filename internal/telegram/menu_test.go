package telegram

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"dutybot/internal/core"
)

func TestCalendarMenuAssignsDutyByName(t *testing.T) {
	b, repo, _ := fixture()
	b.app.Service = core.NewService(repo, func() time.Time { return b.now() })
	var view requestPayload
	var ack string
	b.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		method, payload := readRequest(t, r)
		switch method {
		case "sendMessage", "editMessageText":
			view = payload
		case "answerCallbackQuery":
			ack = payload.Text
		default:
			t.Fatalf("unexpected method %s", method)
		}
		return response(200, `{"ok":true,"result":true}`), nil
	})
	m := &message{From: &sender{ID: 703}, Text: "/start", ID: 100}
	m.Chat.ID, m.Chat.Type = 703, "private"
	ctx := context.Background()
	if err := b.handle(ctx, update{Message: m}); err != nil {
		t.Fatal(err)
	}
	click := func(data string) {
		t.Helper()
		for _, row := range view.Keys.Rows {
			for _, key := range row {
				if key.Data == data {
					if err := b.handle(ctx, update{Callback: &callback{ID: "test", From: m.From, Message: m, Data: data}}); err != nil {
						t.Fatal(err)
					}
					return
				}
			}
		}
		t.Fatalf("button %s not found: %+v", data, view.Keys)
	}
	click("ui:calendar")
	click("ui:day:2026-12-07")
	click("ui:duty:2026-12-07")
	click("ui:assign:2026-12-07:42")
	if l := repo.lessons["2026-12-07"]; l.Duty == nil || l.Duty.UserID != 42 || l.AssignmentType != "manual" || !strings.Contains(view.Text, "Ben") {
		t.Fatalf("assignment not reflected in card: %+v, %q", l, view.Text)
	}
	if !strings.Contains(ack, "назначен") {
		t.Fatalf("missing callback acknowledgement: %q", ack)
	}
}

func TestCommanderCanPreviewMorningPollOnlyInTestMode(t *testing.T) {
	b, _, _ := fixture()
	b.app.ChatID = 703
	var view requestPayload
	var ack string
	b.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		method, payload := readRequest(t, r)
		switch method {
		case "sendMessage":
			view = payload
		case "answerCallbackQuery":
			ack = payload.Text
		default:
			t.Fatalf("unexpected method %s", method)
		}
		return response(200, `{"ok":true,"result":true}`), nil
	})
	m := &message{From: &sender{ID: 703}, Text: "/start"}
	m.Chat.ID, m.Chat.Type = 703, "private"
	ctx := context.Background()
	click := func(data string) {
		t.Helper()
		view = requestPayload{}
		if err := b.handle(ctx, update{Callback: &callback{ID: "test", From: m.From, Message: m, Data: data}}); err != nil {
			t.Fatal(err)
		}
	}
	b.app.TestMode = true
	if err := b.handle(ctx, update{Message: m}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(view.Text, "commander") || !hasMenuButton(view.Keys, "ui:test_messages") {
		t.Fatalf("preview missing from test commander menu: %q, %+v", view.Text, view.Keys)
	}
	click("ui:test_messages")
	if !hasMenuButton(view.Keys, "ui:preview") || view.Keys.Rows[0][0].Text != "Утренний алерт в личку" {
		t.Fatalf("unexpected private preview menu: %+v", view.Keys)
	}
	click("ui:preview")
	if view.ChatID != 703 || !hasMenuButton(view.Keys, "vote:absent:2026-12-07") {
		t.Fatalf("preview did not send the poll to the test account: %+v", view)
	}
	click("vote:absent:2026-12-07")
	if !strings.Contains(ack, "members only") {
		t.Fatalf("preview unexpectedly let commander vote: %q", ack)
	}
	b.app.ChatID = -100123
	click("ui:test_messages")
	if !hasMenuButton(view.Keys, "ui:preview") || view.Keys.Rows[0][0].Text != "Утренний алерт в группу" {
		t.Fatalf("unexpected group preview menu: %+v", view.Keys)
	}
	click("ui:preview")
	if view.ChatID != -100123 || !hasMenuButton(view.Keys, "vote:absent:2026-12-07") || ack != "Тестовый алерт отправлен в группу." {
		t.Fatalf("private preview did not send the poll to the test group: %+v", view)
	}
	if view.ThreadID != nil {
		t.Fatal("plain group alert unexpectedly included a topic ID")
	}
	b.app.ThreadID = 42
	click("ui:test_messages")
	if view.ThreadID != nil || view.Keys.Rows[0][0].Text != "Утренний алерт в тему" {
		t.Fatalf("unexpected private menu for topic delivery: %+v", view)
	}
	click("ui:preview")
	if view.ChatID != -100123 || view.ThreadID == nil || *view.ThreadID != 42 || ack != "Тестовый алерт отправлен в тему." {
		t.Fatalf("alert did not target the configured topic: %+v, %q", view, ack)
	}
	b.app.TestMode = false
	if err := b.handle(ctx, update{Message: m}); err != nil {
		t.Fatal(err)
	}
	if hasMenuButton(view.Keys, "ui:test_messages") {
		t.Fatal("preview is visible outside test mode")
	}
	click("ui:preview")
	if view.ChatID != 0 || !strings.Contains(ack, "устарела") {
		t.Fatalf("preview was not rejected outside test mode: %+v, %q", view, ack)
	}
}

func TestHomeShowsPersonalDutyAndScopedAbsences(t *testing.T) {
	b, repo, _ := fixture()
	ctx := context.Background()
	repo.history = []core.HistoryEntry{{Date: "2026-11-30", Result: "no_duty"}}
	repo.queues = append(repo.queues, core.GroupQueue{GroupID: 2, Members: []int64{46}})
	b.app.Roster = append(b.app.Roster, User{ID: 46, Name: "Eve", GroupID: 2, Role: "member"})
	repo.attendance["2026-11-30"] = core.Attendance{41: "confirmed_absent", 46: "absent"}
	repo.attendance["2026-12-07"] = core.Attendance{41: "absent", 46: "confirmed_absent"}
	entries, err := b.schedule(ctx, b.now())
	if err != nil {
		t.Fatal(err)
	}
	text, keys := b.home(ctx, b.app.Users[703], entries, b.now())
	for _, line := range []string{"Пн 07.12 · Ben · предварительно", "← Пн 30.11 · 1: Ada", "→ Пн 07.12 · 1: Ada", "→ Пн 14.12 · нет отметок об отсутствии"} {
		if !strings.Contains(text, line) {
			t.Errorf("commander home missing %q in %q", line, text)
		}
	}
	if strings.Contains(text, "Eve") || strings.Contains(text, "10.12") || !hasMenuButton(*keys, "ui:attendance:2026-12-14") {
		t.Fatalf("unexpected commander home: %q, %+v", text, keys)
	}
	if hasMenuButton(*keys, "ui:past_absences") {
		t.Fatal("commander received the admin history button")
	}
	text, keys = b.home(ctx, User{ID: 45, Role: "admin"}, entries, b.now())
	for _, block := range []string{
		"Ближайшее: Пн 07.12 · Ben",
		"Следующее: Пн 14.12",
		"Посещаемость · Пн 07.12\nВсего: 3 · Отсутствуют: 2\n\nГр. 1: отсутствуют 1 из 2\nГр. 2: отсутствуют 1 из 1",
	} {
		if !strings.Contains(text, block) {
			t.Errorf("admin home missing %q in %q", block, text)
		}
	}
	if strings.Contains(text, "10.12") || strings.Contains(text, "30.11") || strings.Contains(text, "Посещаемость · Пн 14.12") || hasMenuButton(*keys, "ui:past_absences") || hasMenuButton(*keys, "ui:attendance:2026-12-14") || !hasMenuButton(*keys, "ui:attendance:2026-12-07") {
		t.Fatalf("unexpected admin home: %q, %+v", text, keys)
	}
	text, _ = b.home(ctx, b.app.Users[701], entries, b.now())
	if !strings.Contains(text, "Моё следующее дежурство\nВ текущем расписании дежурства нет.") || strings.Contains(text, "Отсутствия") {
		t.Fatalf("unexpected member home: %q", text)
	}
	text, _ = b.home(ctx, b.app.Users[702], entries, b.now())
	if !strings.Contains(text, "Моё следующее дежурство\nПн 07.12") {
		t.Fatalf("assigned member did not see own duty: %q", text)
	}
}

func TestAdminAlertQuickReplacement(t *testing.T) {
	b, repo, calendar := fixture()
	b.app.Users[705] = User{ID: 45, Role: "admin"}
	b.app.Service = core.NewService(repo, func() time.Time { return b.now() })
	var view requestPayload
	var ack string
	var edits int
	b.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		method, p := readRequest(t, r)
		switch method {
		case "editMessageText":
			edits++
			view = p
		case "answerCallbackQuery":
			ack = p.Text
		default:
			t.Fatalf("unexpected method %s", method)
		}
		return response(200, `{"ok":true,"result":true}`), nil
	})
	click := func(id int64, data string) {
		t.Helper()
		m := &message{ID: 100}
		m.Chat.ID, m.Chat.Type = id, "private"
		if err := b.handle(context.Background(), update{Callback: &callback{ID: "test", From: &sender{ID: id}, Message: m, Data: data}}); err != nil {
			t.Fatal(err)
		}
	}
	const first = "ui:skip_duty:2026-12-07:41"
	const second = "ui:skip_duty:2026-12-07:42"
	click(703, first)
	if repo.writes != 0 {
		t.Fatal("commander was allowed to skip")
	}
	click(705, first)
	if repo.writes != 1 || repo.attendance["2026-12-07"][41] != "absent" || !strings.Contains(view.Text, "Ближайшее: Пн 07.12 · Ben") || !hasMenuButton(view.Keys, second) {
		t.Fatalf("first replacement was not reflected in the alert: %+v, %q", view, ack)
	}
	click(705, first)
	if repo.writes != 1 || edits != 1 || !strings.Contains(ack, "уже изменился") {
		t.Fatalf("replayed button was not rejected: %q, writes=%d", ack, repo.writes)
	}
	b.now = func() time.Time { return calendar[1].Lock }
	click(705, second)
	if repo.writes != 1 || !strings.Contains(ack, "уже нельзя") {
		t.Fatalf("replacement after lock was not rejected: %q, writes=%d", ack, repo.writes)
	}
}

func hasMenuButton(keys keyboard, data string) bool {
	for _, row := range keys.Rows {
		for _, key := range row {
			if key.Data == data {
				return true
			}
		}
	}
	return false
}
