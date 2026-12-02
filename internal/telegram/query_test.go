package telegram

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestQueryCommandsRequirePrivateChatAndActiveRole(t *testing.T) {
	b, _, _ := fixture()
	b.app.Users[701] = User{ID: 41, Name: "Ada", Role: "admin"} // Stale role; the roster still says member.
	var replies []requestPayload
	b.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		_, p := readRequest(t, r)
		replies = append(replies, p)
		return response(200, `{"ok":true,"result":{}}`), nil
	})
	for _, tc := range []struct{ chatType, command, want string }{
		{"group", "/audit", ""},
		{"private", "/audit", "not allowed"},
		{"private", "/queues", "Ada (#41)"},
		{"private", "/history date=2026-02-31", "Usage:"},
		{"private", "/history group=2 group=1", "Usage:"},
	} {
		replies = nil
		m := &message{From: &sender{ID: 701}, Text: tc.command}
		m.Chat.ID, m.Chat.Type = 701, tc.chatType
		if err := b.handle(context.Background(), update{Message: m}); err != nil {
			t.Fatal(err)
		}
		if tc.want == "" {
			if len(replies) != 0 {
				t.Fatalf("%s in %s unexpectedly replied: %+v", tc.command, tc.chatType, replies)
			}
		} else if len(replies) != 1 || !strings.Contains(replies[0].Text, tc.want) {
			t.Fatalf("%s: replies = %+v, want %q", tc.command, replies, tc.want)
		}
	}
}
