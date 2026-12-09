// Package tgreview lets the editors publish or reject a draft from the
// buttons under its Telegram message, without opening the admin.
//
// Telegram says which chat a button was pressed in, not which editor pressed
// it: only presses coming from the chat the settings name are accepted
// (decided 2026-12-10 by the owner, whose chat has no one else in it), and
// the post's history records the change as the system's, like the automatic
// rejection, with "via": "telegram". Anything that needs a reason or a note
// (denying a published post) stays in the admin.
package tgreview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"strings"

	"dramadar-backend/internal/auth"
	"dramadar-backend/internal/httpx"
	"dramadar-backend/internal/notify"
	"dramadar-backend/internal/review"
)

// Actions a button may ask for, as the first part of its callback data.
const (
	actionPublish = "pub"
	actionReject  = "rej"
)

// Buttons are the buttons under a draft's message.
func Buttons(postID string) []notify.Button {
	return []notify.Button{
		{Text: "✅ Publish", Data: actionPublish + ":" + postID},
		{Text: "🚫 Reject", Data: actionReject + ":" + postID},
	}
}

// Service applies the presses.
type Service struct {
	review *review.Service
	notify *notify.Service
	logger *slog.Logger
	// URL replaces Telegram's address in tests.
	URL string
}

// NewService creates a Service.
func NewService(rev *review.Service, n *notify.Service, logger *slog.Logger) *Service {
	return &Service{review: rev, notify: n, logger: logger}
}

// update is the part of Telegram's update we read.
type update struct {
	CallbackQuery *struct {
		ID      string `json:"id"`
		Data    string `json:"data"`
		Message *struct {
			MessageID int64  `json:"message_id"`
			Text      string `json:"text"`
			Chat      *struct {
				ID int64 `json:"id"`
			} `json:"chat"`
		} `json:"message"`
	} `json:"callback_query"`
}

// Handle applies one update. It answers nil for anything it does not act on
// (another kind of update, another chat), so Telegram does not resend it.
func (s *Service) Handle(ctx context.Context, body []byte) error {
	var u update
	if err := json.Unmarshal(body, &u); err != nil {
		return nil
	}
	q := u.CallbackQuery
	if q == nil || q.Message == nil || q.Message.Chat == nil {
		return nil
	}
	cfg, err := s.notify.Settings(ctx)
	if err != nil {
		return err
	}
	// Only the chat the settings name: a bot added to another group does nothing there
	if !cfg.Ready() || cfg.ChatID != fmt.Sprint(q.Message.Chat.ID) {
		return nil
	}
	tg := notify.Telegram{Token: cfg.Token, ChatID: cfg.ChatID, URL: s.URL}

	action, postID, found := strings.Cut(q.Data, ":")
	if !found || postID == "" {
		return tg.Answer(ctx, q.ID, "")
	}
	to := review.StatePublished
	done := "✅ Published from Telegram"
	if action == actionReject {
		to, done = review.StateRejected, "🚫 Rejected from Telegram"
	} else if action != actionPublish {
		return tg.Answer(ctx, q.ID, "")
	}

	// No editor: the history records it as the system's, as the automatic rejection does
	_, err = s.review.SetStateVia(ctx, auth.Editor{}, postID, to, review.Removal{}, "telegram")
	switch {
	case errors.Is(err, review.ErrNotFound):
		return s.replace(ctx, tg, q.ID, q.Message.MessageID, q.Message.Text, "⛔️ The post is gone (deleted or already handled)")
	case err != nil:
		var te *review.TransitionError
		if errors.As(err, &te) {
			return s.replace(ctx, tg, q.ID, q.Message.MessageID, q.Message.Text, "⛔️ Already handled in the admin")
		}
		s.logger.ErrorContext(ctx, "telegram review", "post", postID, "to", to, "err", err)
		return tg.Answer(ctx, q.ID, "Could not do it, try the admin")
	}
	return s.replace(ctx, tg, q.ID, q.Message.MessageID, q.Message.Text, done)
}

// replace closes the button's spinner and rewrites the message with what
// happened, taking its buttons away so it cannot be pressed again.
func (s *Service) replace(ctx context.Context, tg notify.Telegram, callbackID string, messageID int64, text, outcome string) error {
	if err := tg.Answer(ctx, callbackID, outcome); err != nil {
		s.logger.WarnContext(ctx, "telegram answer", "err", err)
	}
	return tg.Replace(ctx, messageID, html.EscapeString(text)+"\n"+html.EscapeString(outcome), nil)
}

// Register mounts the webhook Telegram posts updates to. The path carries a
// secret (the bot token's own secret part is not used): only Telegram, told
// that address by setWebhook, knows it.
//
//	POST /telegram/{secret}
func Register(r *httpx.Router, svc *Service, secret string, logger *slog.Logger) {
	if svc == nil || secret == "" {
		return
	}
	r.Handle(http.MethodPost, "/telegram/{secret}", func(w http.ResponseWriter, req *http.Request) {
		// Compare in constant time: the path is the only thing guarding this route
		if !httpx.SecretEqual(req.PathValue("secret"), secret) {
			httpx.Error(w, http.StatusNotFound, "Not found")
			return
		}
		body, err := httpx.ReadBody(req, 64*1024)
		if err != nil {
			httpx.Error(w, http.StatusBadRequest, "Invalid request")
			return
		}
		if err := svc.Handle(req.Context(), body); err != nil {
			httpx.InternalError(w, req, logger, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}
