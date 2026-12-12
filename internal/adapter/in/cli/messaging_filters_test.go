package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

type inboxStubGateway struct {
	port.PikGateway
	gotFilter, gotQuery string
	gotPage             int
	gotSaveID           int
	gotSaved            *bool
}

func (g *inboxStubGateway) ListConversations(_ context.Context, filter, query string, page int) (domain.ConversationList, error) {
	g.gotFilter, g.gotQuery, g.gotPage = filter, query, page
	switch filter {
	case "questions":
		lid := 77
		return domain.ConversationList{Filter: filter, Page: page, Conversations: []domain.Conversation{}, HasMore: true,
			Questions: []domain.InboxQuestion{{ID: 11, ListingID: &lid, ListingTitle: "Bicikl", Question: "Dostupno?", AskerUsername: "kupac"}}}, nil
	case "unread":
		return domain.ConversationList{Filter: filter, Page: page, Truncated: true, HasMore: true, NextPage: page + 10, ScannedPages: 10,
			Conversations: []domain.Conversation{{ID: 5, Seen: false, UnreadCount: 2, Sender: domain.MessageParticipant{Username: "prodavac"}}}}, nil
	}
	return domain.ConversationList{Filter: filter, Page: page, Conversations: []domain.Conversation{}}, nil
}

func (g *inboxStubGateway) ListMessages(context.Context, int, int) (domain.MessageThread, error) {
	return domain.MessageThread{}, nil
}

func (g *inboxStubGateway) SendMessage(context.Context, domain.SendMessageInput) (domain.DirectMessage, error) {
	return domain.DirectMessage{}, nil
}

func (g *inboxStubGateway) MarkConversationSeen(context.Context, int) error { return nil }

func (g *inboxStubGateway) SetConversationSaved(_ context.Context, id int, saved bool) (domain.ConversationSaveResult, error) {
	g.gotSaveID, g.gotSaved = id, &saved
	action := "save"
	if !saved {
		action = "unsave"
	}
	return domain.ConversationSaveResult{ConversationID: id, Action: action, Saved: &saved, Changed: true, Message: action + "d"}, nil
}

var (
	_ port.PikMessagingGateway        = (*inboxStubGateway)(nil)
	_ port.PikConversationSaveGateway = (*inboxStubGateway)(nil)
)

func TestCLIMessagesFilters(t *testing.T) {
	gw := &inboxStubGateway{}
	run := func(args ...string) (int, string) {
		var out bytes.Buffer
		code := Run(context.Background(), append([]string{"pik", "messages"}, args...), gw, &out)
		return code, out.String()
	}

	if code, out := run("list", "--filter", "unread"); code != 0 || gw.gotFilter != "unread" || !strings.Contains(out, "[2 unread]") || !strings.Contains(out, "continue with --page 11") {
		t.Fatalf("unread: code=%d filter=%s out=%s", code, gw.gotFilter, out)
	}
	if code, out := run("list", "--filter", "questions"); code != 0 || !strings.Contains(out, "Q11  kupac on #77 Bicikl  [unanswered]") || !strings.Contains(out, "--page 2") {
		t.Fatalf("questions: code=%d out=%s", code, out)
	}
	if code, out := run("list", "--filter", "questions", "--jsonl"); code != 0 || !strings.Contains(out, `"question":"Dostupno?"`) {
		t.Fatalf("questions jsonl: code=%d out=%s", code, out)
	}
	if code, out := run("list", "--filter=questions", "--json"); code != 0 {
		t.Fatalf("questions json: code=%d out=%s", code, out)
	} else {
		var list domain.ConversationList
		if err := json.Unmarshal([]byte(out), &list); err != nil || len(list.Questions) != 1 {
			t.Fatalf("questions json decode: %v %s", err, out)
		}
	}
	if code, _ := run("list", "--saved"); code != 0 || gw.gotFilter != "saved" {
		t.Fatalf("--saved: code=%d filter=%s", code, gw.gotFilter)
	}
	if code, out := run("list"); code != 0 || gw.gotFilter != "inbox" || !strings.Contains(out, "No conversations found.") {
		t.Fatalf("default inbox: code=%d out=%s", code, out)
	}

	gw.gotFilter = ""
	for _, args := range [][]string{{"list", "--filter", "unseen"}, {"list", "--saved", "--filter", "unread"}, {"list", "--page=10001"}} {
		if code, out := run(args...); code == 0 || gw.gotFilter != "" {
			t.Fatalf("%v must fail before the gateway: code=%d out=%s", args, code, out)
		}
	}
}

func TestCLIMessagesSaveUnsave(t *testing.T) {
	gw := &inboxStubGateway{}
	var out bytes.Buffer
	if code := Run(context.Background(), []string{"pik", "messages", "save", "42"}, gw, &out); code != 0 || gw.gotSaveID != 42 || !*gw.gotSaved || !strings.Contains(out.String(), "Conversation #42: saved") {
		t.Fatalf("save: code=%d out=%s", code, out.String())
	}
	out.Reset()
	if code := Run(context.Background(), []string{"pik", "messages", "unsave", "42", "--json"}, gw, &out); code != 0 || *gw.gotSaved || !strings.Contains(out.String(), `"action": "unsave"`) {
		t.Fatalf("unsave: code=%d out=%s", code, out.String())
	}
	out.Reset()
	gw.gotSaveID = 0
	if code := Run(context.Background(), []string{"pik", "messages", "save", "0"}, gw, &out); code == 0 || gw.gotSaveID != 0 {
		t.Fatalf("save 0 must fail before the gateway: code=%d", code)
	}
}
