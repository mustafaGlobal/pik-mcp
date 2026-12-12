package domain

import "testing"

func TestNormalizeConversationFilter(t *testing.T) {
	ok := map[string]string{"": "inbox", "Inbox": "inbox", " saved ": "saved", "UNREAD": "unread", "questions": "questions"}
	for in, want := range ok {
		if got, err := NormalizeConversationFilter(in); err != nil || got != want {
			t.Errorf("NormalizeConversationFilter(%q) = %q, %v", in, got, err)
		}
	}
	for _, bad := range []string{"search", "unseen", "question", "all"} {
		if _, err := NormalizeConversationFilter(bad); err == nil {
			t.Errorf("NormalizeConversationFilter(%q) must fail", bad)
		}
	}
}

func TestValidateConversationPage(t *testing.T) {
	if p, err := ValidateConversationPage(0); err != nil || p != 1 {
		t.Fatalf("0 -> %d %v", p, err)
	}
	for _, bad := range []int{-1, MaxConversationPage + 1} {
		if _, err := ValidateConversationPage(bad); err == nil {
			t.Fatalf("%d must fail", bad)
		}
	}
}

func TestConversationIsUnread(t *testing.T) {
	if (Conversation{Seen: true}).IsUnread() {
		t.Fatal("seen with 0 unread is read")
	}
	if !(Conversation{Seen: false}).IsUnread() || !(Conversation{Seen: true, UnreadCount: 2}).IsUnread() {
		t.Fatal("unseen or unread count > 0 is unread")
	}
}
