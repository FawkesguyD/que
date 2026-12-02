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
