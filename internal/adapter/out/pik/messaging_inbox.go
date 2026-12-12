package pik

// Q&A inbox and saved conversations.
//
// API contract (api.olx.ba, Bearer auth), routes probed anonymously on
// 2026-12-12:
//
//	GET  /user/questions?page=N        401: route exists. Q&A inbox
//	                                   (questions on the user's listings).
//	POST /conversations/:id/save       Saves. Verified live 2026-12-12: it
//	                                   always saves, whatever the body.
//	POST /conversations/:id/delete-save
//	                                   Unsaves (the web app's route; verified
//	                                   live 2026-12-12).
//	GET  /conversations/:id/messages   meta.saved tells whether a
//	                                   conversation is saved (already decoded
//	                                   by ListMessages).
//
// SetConversationSaved reads meta.saved before and after the POST and fails
// if the state did not change.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
)

// listInboxQuestions returns one page of the Q&A inbox.
func (c *Client) listInboxQuestions(ctx context.Context, page int) (domain.ConversationList, error) {
	result := domain.ConversationList{
		Conversations: []domain.Conversation{},
		Questions:     []domain.InboxQuestion{},
		Filter:        domain.ConversationFilterQuestions,
		Page:          page,
	}
	endpoint := c.baseURL() + "/user/questions?page=" + strconv.Itoa(page)
	body, err := c.doAuthed(ctx, http.MethodGet, endpoint, nil, true, true)
	if err != nil {
		return domain.ConversationList{}, fmt.Errorf("list questions inbox: %w", err)
	}
	items, meta, err := decodeDataList(body)
	if err != nil {
		return domain.ConversationList{}, fmt.Errorf("decode questions inbox: %w", err)
	}
	if meta != nil && meta.LastPage > 0 && page > meta.LastPage {
		result.Warning = fmt.Sprintf("page %d is past last page %d", page, meta.LastPage)
		return result, nil
	}
	if meta == nil && page > 1 {
		// Without pagination metadata page 2+ cannot be told apart from page 1.
		result.Warning = fmt.Sprintf("page %d is past last page 1", page)
		return result, nil
	}
	for _, raw := range items {
		if q, ok := decodeInboxQuestion(raw); ok {
			result.Questions = append(result.Questions, q)
		}
	}
	result.HasMore = meta != nil && meta.LastPage > 0 && page < meta.LastPage
	return result, nil
}

// UNVERIFIED: the Q&A inbox item shape was not captured. Keys follow the
// public GET /listings/:id/questions item ({id, question, user, reply[],
// created_at}) plus a guessed embedded listing / listing_id.
func decodeInboxQuestion(raw json.RawMessage) (domain.InboxQuestion, bool) {
	obj := jsonObject(raw)
	if obj == nil {
		return domain.InboxQuestion{}, false
	}
	id := jsonInt(jsonFirst(obj, "id"))
	if id == nil {
		return domain.InboxQuestion{}, false
	}
	q := domain.InboxQuestion{
		ID:       *id,
		Question: cleanText(jsonString(jsonFirst(obj, "question", "content", "text", "body"))),
	}
	if listing := jsonObject(jsonFirst(obj, "listing", "article")); listing != nil {
		q.ListingID = jsonInt(jsonFirst(listing, "id"))
		q.ListingTitle = cleanText(jsonString(jsonFirst(listing, "title", "name")))
	}
	if q.ListingID == nil {
		q.ListingID = jsonInt(jsonFirst(obj, "listing_id", "article_id"))
	}
	if q.ListingTitle == "" {
		q.ListingTitle = cleanText(jsonString(jsonFirst(obj, "listing_title")))
	}
	if q.ListingID != nil {
		q.ListingURL = "https://olx.ba/artikal/" + strconv.Itoa(*q.ListingID)
	}
	if user := jsonObject(jsonFirst(obj, "user", "sender", "author")); user != nil {
		q.AskerID = jsonInt(jsonFirst(user, "id"))
		q.AskerUsername = cleanText(jsonString(jsonFirst(user, "username", "name")))
	}
	if q.AskerID == nil {
		q.AskerID = jsonInt(jsonFirst(obj, "user_id"))
	}
	var replies []json.RawMessage
	if r := jsonFirst(obj, "reply", "replies", "answers"); r != nil {
		if json.Unmarshal(r, &replies) != nil {
			// A single reply object instead of an array.
			if jsonObject(r) != nil {
				replies = []json.RawMessage{r}
			}
		}
	}
	q.ReplyCount = len(replies)
	q.Answered = q.ReplyCount > 0
	if answered := jsonBool(jsonFirst(obj, "answered", "has_reply")); answered != nil && *answered {
		q.Answered = true
	}
	q.CreatedAt = jsonTimestamp(jsonFirst(obj, "created_at"))
	return q, true
}

// conversationSaved reads meta.saved of GET /conversations/:id/messages; nil
// means the field was missing.
func (c *Client) conversationSaved(ctx context.Context, conversationID int) (*bool, error) {
	endpoint := fmt.Sprintf("%s/conversations/%d/messages?page=1", c.baseURL(), conversationID)
	body, err := c.doAuthed(ctx, http.MethodGet, endpoint, nil, true, true)
	if err != nil {
		return nil, err
	}
	obj := jsonObject(body)
	if obj == nil {
		return nil, fmt.Errorf("unexpected messages payload for conversation %d", conversationID)
	}
	meta := jsonObject(obj["meta"])
	if meta == nil {
		return nil, nil
	}
	return jsonBool(jsonFirst(meta, "saved")), nil
}

// SetConversationSaved implements port.PikConversationSaveGateway.
func (c *Client) SetConversationSaved(ctx context.Context, conversationID int, saved bool) (domain.ConversationSaveResult, error) {
	action := "save"
	if !saved {
		action = "unsave"
	}
	if conversationID <= 0 {
		return domain.ConversationSaveResult{}, fmt.Errorf("conversation_id must be positive")
	}
	result := domain.ConversationSaveResult{ConversationID: conversationID, Action: action}

	before, err := c.conversationSaved(ctx, conversationID)
	if err != nil {
		return domain.ConversationSaveResult{}, fmt.Errorf("%s conversation %d: %w", action, conversationID, err)
	}
	if before != nil && *before == saved {
		result.Saved = before
		result.Message = "already " + savedWord(saved) + "; nothing changed"
		return result, nil
	}

	// Live check (2026-12-12): POST .../save always saves, whatever the
	// body; the web app unsaves with POST .../delete-save, the same pair the
	// listing and user favorites use.
	route := "save"
	if !saved {
		route = "delete-save"
	}
	endpoint := fmt.Sprintf("%s/conversations/%d/%s", c.baseURL(), conversationID, route)
	if _, err := c.doAuthed(ctx, http.MethodPost, endpoint, []byte("{}"), true, true); err != nil {
		return domain.ConversationSaveResult{}, fmt.Errorf("%s conversation %d: %w", action, conversationID, err)
	}

	after, err := c.conversationSaved(ctx, conversationID)
	if err != nil || after == nil {
		result.Changed = true
		result.Message = "request accepted; the new state could not be read back"
		return result, nil
	}
	result.Saved = after
	if *after != saved {
		return result, fmt.Errorf("%s conversation %d: OLX.ba still reports it as %s", action, conversationID, savedWord(*after))
	}
	result.Changed = true
	result.Message = savedWord(saved)
	return result, nil
}

func savedWord(saved bool) string {
	if saved {
		return "saved"
	}
	return "not saved"
}
