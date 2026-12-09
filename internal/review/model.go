// Package review is the editorial side of posts, used by the admin UI:
// listing posts by state, editing them, moving them through the review
// workflow and managing their news links. Every change is audited.
package review

import (
	"encoding/json"
	"time"

	"dramadar-backend/internal/post"
)

// Post states.
const (
	StateDraft     = "draft"
	StatePublished = "published"
	StateRejected  = "rejected"
	StateRemoved   = "removed"
)

// States lists every state, in the order the admin UI shows them.
var States = []string{StateDraft, StatePublished, StateRejected, StateRemoved}

// transitions lists the allowed state changes.
var transitions = map[string][]string{
	StateDraft:     {StatePublished, StateRejected},
	StateRejected:  {StateDraft},
	StatePublished: {StateRemoved},
	StateRemoved:   {StatePublished},
}

// PageSize is the number of posts per admin list page.
const PageSize = 20

// Summary is a post as shown in the admin list.
type Summary struct {
	ID         string        `json:"id"`
	State      string        `json:"state"`
	PostedAt   time.Time     `json:"postedAt"`
	UpdatedAt  time.Time     `json:"updatedAt"`
	Subject    *post.Subject `json:"subject"`
	Location   string        `json:"location"`
	Summary    string        `json:"summary"`
	Tags       []string      `json:"tags"`
	Categories []string      `json:"categories"`
	Status     string        `json:"status"`
	Group      string        `json:"group"`
	// Participants are the people, shops and organizations the post is about,
	// as the analysis found them (may be empty).
	Participants []string `json:"participants"`
	// Author is the name of the person or page that wrote the post ("" when unknown).
	Author string `json:"author"`
	// Removal is why the post was taken down; absent unless it is.
	Removal *Removal `json:"removal,omitempty"`
	// Duplicates is how many other posts repeat this one's content (they are
	// not listed).
	Duplicates int `json:"duplicates"`
	// URL is the address of the original post; "" when a manual post has none.
	URL string `json:"url"`
	// Relevance says whether the post is drama or breaking news: "relevant",
	// "irrelevant", or "unknown" while the classifier has not judged it.
	Relevance string `json:"relevance"`
	// Origin is "ai" (crawled and analyzed) or "manual" (typed in by an editor).
	Origin string `json:"origin"`
	// ExpiresAt is when a crawled draft will be rejected by the system if no
	// editor acts on it (DraftPatience after its last activity); absent for
	// other posts.
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
}

// ListResponse is one page of posts in a state, plus the count of every state.
type ListResponse struct {
	Items    []Summary      `json:"items"`
	Total    int            `json:"total"`
	Page     int            `json:"page"`
	PageSize int            `json:"pageSize"`
	Counts   map[string]int `json:"counts"`
	// ExpiringDrafts (review queue only) counts, by label and whatever the
	// filters, the crawled drafts the system will reject within
	// ExpiringWithin: so the queue can point at labels it is not showing.
	ExpiringDrafts map[string]int `json:"expiringDrafts,omitempty"`
}

// MediaItem is a post's media with its redaction state.
type MediaItem struct {
	post.MediaItem
	// Redaction is "pending", "blurred" or "failed"; only "blurred" is public.
	Redaction string `json:"redaction"`
}

// AuditEntry is one editorial action on a post.
type AuditEntry struct {
	Action  string          `json:"action"`
	Details json.RawMessage `json:"details"`
	Editor  string          `json:"editor"`
	At      time.Time       `json:"at"`
}

// Post is everything an editor needs to review a post.
type Post struct {
	ID          string        `json:"id"`
	State       string        `json:"state"`
	Origin      string        `json:"origin"`
	PostedAt    time.Time     `json:"postedAt"`
	CreatedAt   time.Time     `json:"createdAt"`
	UpdatedAt   time.Time     `json:"updatedAt"`
	PublishedAt *time.Time    `json:"publishedAt"`
	ReviewedAt  *time.Time    `json:"reviewedAt"`
	ReviewedBy  *string       `json:"reviewedBy"`
	Subject     *post.Subject `json:"subject"`
	Location    string        `json:"location"`
	Summary     string        `json:"summary"`
	// Content is the post's text exactly as crawled, which is also what is
	// shown publicly.
	Content    string   `json:"content"`
	Tags       []string `json:"tags"`
	Categories []string `json:"categories"`
	// Author is the name of the person or page that wrote the post ("" when
	// unknown); for editors only.
	Author string `json:"author"`
	// Participants as the analysis found them (may be empty); not editable.
	Participants  []string            `json:"participants"`
	Status        string              `json:"status"`
	AISummary     post.AISummary      `json:"aiSummary"`
	Source        post.Source         `json:"source"`
	Archive       post.Archive        `json:"archive"`
	Media         []MediaItem         `json:"media"`
	VerifiedLinks []post.VerifiedLink `json:"verifiedLinks"`
	// AllowedStates are the states the post can move to from its current one.
	AllowedStates []string     `json:"allowedStates"`
	History       []AuditEntry `json:"history"`
	// Removal is why the post was taken down; absent unless it is.
	Removal *Removal `json:"removal,omitempty"`
}

// RemovalReasons are why an editor can take a post down (the admin shows them
// in Vietnamese): a takedown request from someone it names, false information,
// privacy, a legal demand, a duplicate, or something else (a note is then needed).
var RemovalReasons = []string{"request", "false", "privacy", "legal", "duplicate", "other"}

// Removal is why a post was taken down.
type Removal struct {
	Reason string `json:"reason"`
	Note   string `json:"note"`
}

// removalOf is the post's removal, nil when it has no reason.
func removalOf(reason *string, note string) *Removal {
	if reason == nil {
		return nil
	}
	return &Removal{Reason: *reason, Note: note}
}

// Update is the editable fields of a post (all are replaced). The text is not
// editable: posts are published as crawled.
type Update struct {
	Subject    *post.Subject `json:"subject"`
	Location   string        `json:"location"`
	Summary    string        `json:"summary"`
	Tags       []string      `json:"tags"`
	Categories []string      `json:"categories"`
	Status     string        `json:"status"`
}

// LinkInput is a news link as sent by the admin UI.
type LinkInput struct {
	Title       string    `json:"title"`
	Publisher   string    `json:"publisher"`
	URL         string    `json:"url"`
	PublishedAt time.Time `json:"publishedAt"`
}

// NewPost is a post typed in by an editor. It becomes a draft and is published
// as pasted, like a crawled post. Tags are its topics written as labels (the
// admin sends one tag per category).
type NewPost struct {
	GroupID  string    `json:"groupId"`
	URL      string    `json:"url"`
	PostedAt time.Time `json:"postedAt"`
	// Content is the original post's text as pasted.
	Content    string   `json:"content"`
	Summary    string   `json:"summary"`
	Location   string   `json:"location"`
	Categories []string `json:"categories"`
	Tags       []string `json:"tags"`
}
