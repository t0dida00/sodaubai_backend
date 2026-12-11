// Package post is the public read side of posts: the JSON model shared with
// the UI (dramarada src/types/post.ts — keep in sync), keyword search,
// storage and the /posts handlers.
package post

import (
	"strings"
	"time"
)

// Subject is the shop/brand/page/public figure a post is about.
type Subject struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// Source is the group a post was crawled from.
type Source struct {
	Group string `json:"group"`
	URL   string `json:"url"`
	// Logo of the group; nil → the UI draws initials.
	Logo *string `json:"logo"`
}

// Post is a published post as shown in lists.
type Post struct {
	ID string `json:"id"`
	// PostedAt is when the post was written on the platform.
	PostedAt time.Time `json:"postedAt"`
	// PublishedAt is when an editor published it here, which is what the public
	// list sorts and filters by: a post published today belongs at the top even
	// when the original is older (decided 2026-12-11).
	PublishedAt time.Time `json:"publishedAt"`
	// Subject is nil when the post is an incident not tied to a shop/brand.
	Subject    *Subject `json:"subject"`
	Location   string   `json:"location"`
	Summary    string   `json:"summary"`
	Tags       []string `json:"tags"`
	Categories []string `json:"categories"`
	// Status is "verified", "unverified" or "responded".
	Status string `json:"status"`
	Source Source `json:"source"`
}

// MediaItem is an image or video of the post, as crawled (nothing is blurred).
//
// It has two addresses. Src is where the source serves it and is used first.
// FallbackSrc is our own copy (internal/mediastore), used when the source's
// address no longer works; it is left out while there is no copy.
// FallbackPoster is the same for a video's poster.
type MediaItem struct {
	ID             string `json:"id"`
	Type           string `json:"type"`
	Src            string `json:"src"`
	FallbackSrc    string `json:"fallbackSrc,omitempty"`
	Poster         string `json:"poster,omitempty"`
	FallbackPoster string `json:"fallbackPoster,omitempty"`
	Width          int    `json:"width"`
	Height         int    `json:"height"`
}

// MediaBaseURL is the address stored media is reached at by browsers, without
// a trailing slash: by default the frontend's proxy to this API's /media
// route; a bucket's public address when the store is S3/R2 (env
// MEDIA_PUBLIC_URL, set at start).
var MediaBaseURL = "/api/media"

// StoredURL is the public address of a stored file; "" when there is none.
func StoredURL(key *string) string {
	if key == nil || *key == "" {
		return ""
	}
	return MediaBaseURL + "/" + *key
}

// AISummary is the analyzer's summary. AI features are disabled for now (see
// dramarada CLAUDE.md): the frontend does not show it.
type AISummary struct {
	Text string `json:"text"`
}

// Archive describes the stored copy of the original post.
type Archive struct {
	FirstCrawledAt time.Time `json:"firstCrawledAt"`
	LastUpdatedAt  time.Time `json:"lastUpdatedAt"`
	ExternalID     string    `json:"externalId"`
	OriginalExists bool      `json:"originalExists"`
}

// VerifiedLink is a reputable news article that verified the incident.
type VerifiedLink struct {
	Title       string    `json:"title"`
	Publisher   string    `json:"publisher"`
	URL         string    `json:"url"`
	PublishedAt time.Time `json:"publishedAt"`
}

// Detail is a post with everything shown on its detail page.
type Detail struct {
	Post
	// Content is the post's text exactly as crawled: not edited or redacted.
	Content string `json:"content"`
	// Author is the name of the person or page that wrote the post, as shown on
	// the original; empty when the crawler did not read one.
	Author        string         `json:"author"`
	Media         []MediaItem    `json:"media"`
	AISummary     AISummary      `json:"aiSummary"`
	Archive       Archive        `json:"archive"`
	VerifiedLinks []VerifiedLink `json:"verifiedLinks"`
}

// SearchText is the text keyword search runs on. Fields are joined with
// " | " so a phrase never spans two fields (same as the frontend mock).
func SearchText(p Post) string {
	fields := []string{p.Summary, p.Location}
	if p.Subject != nil {
		fields = append(fields, p.Subject.Name, p.Subject.Kind)
	}
	fields = append(fields, p.Tags...)
	fields = append(fields, p.Source.Group)

	nonEmpty := fields[:0]
	for _, f := range fields {
		if f != "" {
			nonEmpty = append(nonEmpty, f)
		}
	}
	return strings.Join(nonEmpty, " | ")
}

// vietnam is the time zone used for "today" and for formatting times.
// Vietnam has no daylight saving time, so a fixed offset is exact.
var vietnam = time.FixedZone("ICT", 7*60*60)

// InVietnam returns t in Vietnam time, which is how the API formats times.
func InVietnam(t time.Time) time.Time { return t.In(vietnam) }
