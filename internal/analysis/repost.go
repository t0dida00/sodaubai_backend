package analysis

import (
	"context"
	"encoding/json"
	"log/slog"

	"dramadar-backend/internal/classifier"
	"dramadar-backend/internal/jev"
)

// Reposts decides whether post b repeats post a. It is only asked about
// look-alikes (overlap between MaybeSame and SameText): near-identical texts
// are duplicates without asking.
type Reposts interface {
	Repost(ctx context.Context, a, b string) (bool, error)
}

// The yes/no question put to Jev about two look-alike posts, and what is not a yes.
const (
	askRepost = "Post B repeats post A: it is the same text, or the same story told with essentially the same " +
		"content (copied, shared or lightly reworded)."
	notRepost = "B is only about the same topic, the same person or the same place as A, or it is a follow-up " +
		"that brings new information."
)

// Asker puts questions to Jev (jev.Client; a fake in tests).
type Asker interface {
	Ask(ctx context.Context, state any, questions map[string]jev.Question) (map[string]jev.Answer, error)
}

// JevReposts asks TypeSafe's Jev whether B repeats A. Only a clear yes
// (probability at least classifier.Yes) makes a duplicate: when Jev is not
// sure, the post stays for the editors.
type JevReposts struct{ Client Asker }

func (j JevReposts) Repost(ctx context.Context, a, b string) (bool, error) {
	answers, err := j.Client.Ask(ctx, map[string]string{"A": cut(a), "B": cut(b)},
		map[string]jev.Question{"repost": jev.Noul(askRepost, notRepost)})
	if err != nil {
		return false, err
	}
	return answers["repost"].Yes() >= classifier.Yes, nil
}

// ModelReposts asks the analysis model (Hugging Face) instead: used when no
// Jev key is configured.
type ModelReposts struct {
	Model  Model
	Logger *slog.Logger
}

func (m ModelReposts) Repost(ctx context.Context, a, b string) (bool, error) {
	pair, err := json.Marshal(map[string]string{"A": cut(a), "B": cut(b)})
	if err != nil {
		return false, err
	}
	answer, err := m.Model.Complete(ctx, repostPrompt, string(pair))
	if err != nil {
		return false, err
	}
	repost, err := parseRepost(answer)
	if err != nil { // an answer that cannot be read is not a "yes"
		m.Logger.WarnContext(ctx, "duplicate check", "err", err)
	}
	return repost, nil
}
