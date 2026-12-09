package crawler

import (
	"encoding/json"
	"errors"
	"io"
	"sort"
	"strings"
	"time"
)

// Image is a photo attached to a post, at the address the platform served it.
type Image struct {
	URL    string
	Width  int
	Height int
}

// Item is one post read from a group's feed.
type Item struct {
	// ExternalID is the post's id on the platform.
	ExternalID string
	// Text is the post's text exactly as written.
	Text string
	// Author is the name of the person or page that wrote the post, as shown
	// on it; "" when the feed does not give it. Only the name is read: never
	// the avatar or the profile address.
	Author   string
	PostedAt time.Time
	Images   []Image
	Videos   []Video
}

// Video is a video attached to a post, at the address the platform served it.
type Video struct {
	URL string
	// Poster is the still image shown before the video plays; "" when not given.
	Poster string
	Width  int
	Height int
}

// MaxImages and MaxVideos are the most photos and videos kept per post.
const (
	MaxImages = 10
	MaxVideos = 3
)

// Extract finds the posts in the JSON a Facebook group page loads: the data
// embedded in the page and the feed responses fetched while scrolling. Each
// payload holds one or more JSON documents. Posts come back newest first, each
// id once; posts without text or without a time are left out.
//
// Facebook does not document this JSON. A post is recognised as an object with
// a numeric "post_id"; its text is the first "message.text" inside it, its time
// the first "creation_time", its author the name of the first of its "actors",
// its photos the objects typed "Photo", its videos the objects typed "Video"
// that give a plain file address (see bestVideo). A post shared
// inside another ("attached_story") is not read: it is not the group's post.
func Extract(payloads []string) []Item {
	byID := map[string]*Item{}
	var order []string
	for _, p := range payloads {
		for _, doc := range decodeAll(p) {
			walk(doc, func(story map[string]any, id string) {
				found := readStory(story, id)
				cur, ok := byID[id]
				if !ok {
					byID[id] = &found
					order = append(order, id)
					return
				}
				// The same post appears several times, sometimes partially: keep what each copy adds.
				if cur.Text == "" {
					cur.Text = found.Text
				}
				if cur.PostedAt.IsZero() {
					cur.PostedAt = found.PostedAt
				}
				if cur.Author == "" {
					cur.Author = found.Author
				}
				if len(cur.Images) == 0 {
					cur.Images = found.Images
				}
			})
		}
	}

	items := make([]Item, 0, len(order))
	for _, id := range order {
		if it := byID[id]; it.Text != "" && !it.PostedAt.IsZero() {
			items = append(items, *it)
		}
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].PostedAt.After(items[j].PostedAt) })
	return items
}

// decodeAll parses every JSON document in s; anything that is not JSON is skipped.
func decodeAll(s string) []any {
	s = strings.TrimPrefix(strings.TrimSpace(s), "for (;;);")
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var docs []any
	for {
		var v any
		if err := dec.Decode(&v); err != nil {
			if !errors.Is(err, io.EOF) {
				return docs // not JSON, or cut short: keep what was read
			}
			return docs
		}
		docs = append(docs, v)
	}
}

// skipped holds the keys never looked into when reading a post: another post
// shared inside it, and its comments.
var skipped = map[string]bool{"attached_story": true, "feedback": true}

// walk calls onStory for every outermost object that has a post id.
func walk(v any, onStory func(story map[string]any, id string)) {
	switch t := v.(type) {
	case map[string]any:
		if id := postID(t); id != "" {
			onStory(t, id)
			return
		}
		for _, k := range sortedKeys(t) {
			if !skipped[k] {
				walk(t[k], onStory)
			}
		}
	case []any:
		for _, e := range t {
			walk(e, onStory)
		}
	}
}

func postID(m map[string]any) string {
	id, _ := m["post_id"].(string)
	if id == "" {
		return ""
	}
	for _, r := range id {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return id
}

func readStory(story map[string]any, id string) Item {
	it := Item{ExternalID: id}
	seenPhoto := map[string]bool{}
	seenVideo := map[string]bool{}
	var visit func(v any)
	visit = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			if it.Text == "" {
				if msg, ok := t["message"].(map[string]any); ok {
					if text, _ := msg["text"].(string); strings.TrimSpace(text) != "" {
						it.Text = strings.TrimSpace(text)
					}
				}
			}
			if it.PostedAt.IsZero() {
				if n, ok := t["creation_time"].(json.Number); ok {
					if sec, err := n.Int64(); err == nil && sec > 0 {
						it.PostedAt = time.Unix(sec, 0)
					}
				}
			}
			if it.Author == "" {
				if actors, ok := t["actors"].([]any); ok && len(actors) > 0 {
					if actor, ok := actors[0].(map[string]any); ok {
						if name, _ := actor["name"].(string); strings.TrimSpace(name) != "" {
							it.Author = strings.TrimSpace(name)
						}
					}
				}
			}
			if t["__typename"] == "Photo" && len(it.Images) < MaxImages {
				photoID, _ := t["id"].(string)
				if img, ok := bestImage(t); ok && !seenPhoto[photoID] {
					seenPhoto[photoID] = true
					it.Images = append(it.Images, img)
				}
			}
			if t["__typename"] == "Video" && len(it.Videos) < MaxVideos {
				videoID, _ := t["id"].(string)
				if vid, ok := bestVideo(t); ok && !seenVideo[videoID] {
					seenVideo[videoID] = true
					it.Videos = append(it.Videos, vid)
				}
			}
			for _, k := range sortedKeys(t) {
				if !skipped[k] {
					visit(t[k])
				}
			}
		case []any:
			for _, e := range t {
				visit(e)
			}
		}
	}
	visit(story)
	return it
}

// bestImage picks the widest rendition of a photo.
func bestImage(photo map[string]any) (Image, bool) {
	var best Image
	for _, k := range []string{"viewer_image", "photo_image", "image"} {
		m, ok := photo[k].(map[string]any)
		if !ok {
			continue
		}
		uri, _ := m["uri"].(string)
		w, h := intOf(m["width"]), intOf(m["height"])
		if strings.HasPrefix(uri, "https://") && w > 0 && h > 0 && w > best.Width {
			best = Image{URL: uri, Width: w, Height: h}
		}
	}
	return best, best.URL != ""
}

// videoURLKeys are the fields a video's plain file address is found in, the
// best quality first.
var videoURLKeys = []string{"browser_native_hd_url", "playable_url_quality_hd", "browser_native_sd_url", "playable_url"}

// DefaultVideoWidth and DefaultVideoHeight stand in when the feed does not
// give a video's size.
const (
	DefaultVideoWidth  = 1280
	DefaultVideoHeight = 720
)

// bestVideo reads a video's file address, at the best quality given, with its
// poster and size. Only a plain file (one address that plays by itself) is
// read; a video offered only as a segmented stream is left out.
func bestVideo(video map[string]any) (Video, bool) {
	var v Video
	// The address sits on the video itself or in one of its delivery objects
	holders := []map[string]any{video}
	for _, k := range []string{"videoDeliveryLegacyFields", "video_delivery_legacy_fields"} {
		if m, ok := video[k].(map[string]any); ok {
			holders = append(holders, m)
		}
	}
	for _, key := range videoURLKeys {
		for _, h := range holders {
			if uri, _ := h[key].(string); v.URL == "" && strings.HasPrefix(uri, "https://") {
				v.URL = uri
			}
		}
	}
	if v.URL == "" {
		v.URL = progressiveURL(video)
	}
	if v.URL == "" {
		return Video{}, false
	}
	for _, k := range []string{"preferred_thumbnail", "thumbnailImage", "preferredThumbnail"} {
		m, ok := video[k].(map[string]any)
		if !ok {
			continue
		}
		if img, ok := m["image"].(map[string]any); ok {
			m = img
		}
		if uri, _ := m["uri"].(string); v.Poster == "" && strings.HasPrefix(uri, "https://") {
			v.Poster = uri
		}
	}
	for _, pair := range [][2]string{{"original_width", "original_height"}, {"width", "height"}} {
		if w, h := intOf(video[pair[0]]), intOf(video[pair[1]]); v.Width == 0 && w > 0 && h > 0 {
			v.Width, v.Height = w, h
		}
	}
	if v.Width == 0 {
		v.Width, v.Height = DefaultVideoWidth, DefaultVideoHeight
	}
	return v, true
}

// progressiveURL reads the newer shape: a list of whole-file addresses with
// their quality, of which HD is preferred.
func progressiveURL(video map[string]any) string {
	frag, _ := video["videoDeliveryResponseFragment"].(map[string]any)
	result, _ := frag["videoDeliveryResponseResult"].(map[string]any)
	list, _ := result["progressive_urls"].([]any)
	best := ""
	for _, e := range list {
		m, ok := e.(map[string]any)
		if !ok {
			continue
		}
		uri, _ := m["progressive_url"].(string)
		if !strings.HasPrefix(uri, "https://") {
			continue
		}
		meta, _ := m["metadata"].(map[string]any)
		if quality, _ := meta["quality"].(string); quality == "HD" {
			return uri
		}
		if best == "" {
			best = uri
		}
	}
	return best
}

func intOf(v any) int {
	n, ok := v.(json.Number)
	if !ok {
		return 0
	}
	i, err := n.Int64()
	if err != nil {
		return 0
	}
	return int(i)
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
