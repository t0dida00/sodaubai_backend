package crawler

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// ThreadsIDPrefix marks a post read from Threads, as "fb-" marks one read from
// a Facebook group: one platform's post can never collide with another's.
const ThreadsIDPrefix = "th-"

// threadsHosts are the addresses of Threads. The site moved from threads.net
// to threads.com and still answers on both.
var threadsHosts = map[string]bool{
	"threads.com": true, "www.threads.com": true,
	"threads.net": true, "www.threads.net": true,
}

// threadsPath matches the path of a single post: /@someone/post/<shortcode>.
// The user name allows what Threads allows (letters, digits, dot, underscore);
// the shortcode is base64url-ish, as Instagram's media codes are.
var threadsPath = regexp.MustCompile(`^/@([A-Za-z0-9._]{1,40})/post/([A-Za-z0-9_-]{5,30})/?$`)

// ThreadsLink is one post's address, broken into the parts that identify it.
type ThreadsLink struct {
	// Author is the user name in the address, without the "@".
	Author string
	// Code is the post's shortcode, which is its id in the address.
	Code string
	// URL is the address in its canonical form, which is what is stored.
	URL string
}

// ParseThreadsURL reads the address of a single Threads post. It accepts both
// hosts and ignores any query (Threads appends tracking parameters when a post
// is shared), and refuses anything that is not one post: a profile, the feed,
// a search. ok is false then.
func ParseThreadsURL(raw string) (ThreadsLink, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
		return ThreadsLink{}, false
	}
	if !threadsHosts[strings.ToLower(u.Hostname())] {
		return ThreadsLink{}, false
	}
	m := threadsPath.FindStringSubmatch(u.Path)
	if m == nil {
		return ThreadsLink{}, false
	}
	author, code := m[1], m[2]
	// Stored without the query: the tracking parameters of a shared link say who shared it.
	return ThreadsLink{Author: author, Code: code, URL: "https://www.threads.com/@" + author + "/post/" + code}, true
}

// IsThreadsURL reports whether raw is the address of a single Threads post.
func IsThreadsURL(raw string) bool {
	_, ok := ParseThreadsURL(raw)
	return ok
}

// facebookHosts are the addresses of Facebook, for naming the platform of a
// suggested link.
// fb.watch is Facebook's own short link; naming it here keeps this list the
// same as the admin's SOURCE_PLATFORMS, which decides whether the editor is
// asked for a bot account. A host named on one side and not the other left a
// dead end: the admin asked for an account, then the backend refused the link.
var facebookHosts = map[string]bool{
	"facebook.com": true, "www.facebook.com": true,
	"m.facebook.com": true, "web.facebook.com": true, "fb.com": true, "www.fb.com": true,
	"fb.watch": true, "www.fb.watch": true,
}

// PlatformOf names the platform a link belongs to ("facebook", "threads"), or
// "" for any other site. It names the site only: whether that one address can
// actually be read is a separate question (ParseThreadsURL).
func PlatformOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	switch {
	case threadsHosts[host]:
		return "threads"
	case facebookHosts[host]:
		return "facebook"
	}
	return ""
}

// ExtractThreadsPost finds one post in the JSON a Threads post page loads, the
// way Extract finds the posts of a Facebook feed. Threads runs on Meta's own
// stack, so the shape is Instagram's rather than Facebook's:
//
//	a post is an object with a "caption" (its text) and a "taken_at" (its time,
//	unix seconds); its author is "user.username", its photos are
//	"image_versions2.candidates", its videos "video_versions", and several
//	attachments arrive under "carousel_media".
//
// The page holds the post asked for and, under it, the replies to it — other
// people's posts. Only the one whose "code" is the address' shortcode is
// returned, so a reply is never mistaken for the post. ok is false when the
// page held no such post (deleted, private, or a page that did not load).
func ExtractThreadsPost(payloads []string, code string) (Item, bool) {
	var found Item
	var ok bool
	for _, p := range payloads {
		for _, doc := range decodeAll(p) {
			walkThreads(doc, func(post map[string]any) {
				if stringOf(post["code"]) != code {
					return
				}
				it := readThreadsPost(post, code)
				if !ok {
					found, ok = it, true
					return
				}
				// The same post arrives several times, sometimes partially: keep what each copy adds.
				if found.Text == "" {
					found.Text = it.Text
				}
				if found.PostedAt.IsZero() {
					found.PostedAt = it.PostedAt
				}
				if found.Author == "" {
					found.Author = it.Author
				}
				if len(found.Images) == 0 {
					found.Images = it.Images
				}
				if len(found.Videos) == 0 {
					found.Videos = it.Videos
				}
			})
		}
	}
	if !ok || found.Text == "" || found.PostedAt.IsZero() {
		return Item{}, false
	}
	return found, true
}

// walkThreads calls onPost for every object that looks like a Threads post.
// It descends into everything: the post asked for may sit anywhere in the
// page's data, and ExtractThreadsPost picks it out by its shortcode.
func walkThreads(v any, onPost func(post map[string]any)) {
	switch t := v.(type) {
	case map[string]any:
		if isThreadsPost(t) {
			onPost(t)
		}
		for _, k := range sortedKeys(t) {
			walkThreads(t[k], onPost)
		}
	case []any:
		for _, e := range t {
			walkThreads(e, onPost)
		}
	}
}

// isThreadsPost reports whether m is a post: it carries a time and a caption.
func isThreadsPost(m map[string]any) bool {
	if _, ok := m["taken_at"]; !ok {
		return false
	}
	_, ok := m["caption"]
	return ok
}

// readThreadsPost reads one post object.
func readThreadsPost(m map[string]any, code string) Item {
	it := Item{ExternalID: code}
	it.Text = threadsCaption(m["caption"])
	it.PostedAt = unixTime(m["taken_at"])
	it.Author = threadsAuthor(m["user"])
	it.Images, it.Videos = threadsMedia(m)
	return it
}

// threadsCaption reads a post's text; "caption" is an object holding "text",
// and is null on a post that is only a photo.
func threadsCaption(v any) string {
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	return strings.TrimSpace(stringOf(m["text"]))
}

// threadsAuthor reads the name shown on the post. The user name is what
// identifies the account, so it is preferred over the display name. Only the
// name is read: never the avatar or the profile address.
func threadsAuthor(v any) string {
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	if s := strings.TrimSpace(stringOf(m["username"])); s != "" {
		return s
	}
	return strings.TrimSpace(stringOf(m["full_name"]))
}

// threadsMedia reads a post's photos and videos. Several attachments arrive
// under "carousel_media", a single one on the post itself.
func threadsMedia(m map[string]any) ([]Image, []Video) {
	var images []Image
	var videos []Video
	add := func(node map[string]any) {
		// A video node carries a still image too: that is its poster, not a photo of its own.
		if v, ok := bestThreadsVideo(node); ok {
			if len(videos) < MaxVideos {
				videos = append(videos, v)
			}
			return
		}
		if img, ok := bestThreadsImage(node); ok && len(images) < MaxImages {
			images = append(images, img)
		}
	}
	if list, ok := m["carousel_media"].([]any); ok {
		for _, e := range list {
			if node, ok := e.(map[string]any); ok {
				add(node)
			}
		}
		return images, videos
	}
	add(m)
	return images, videos
}

// bestThreadsImage picks the largest rendition of a photo: the candidates are
// the same picture at several sizes.
func bestThreadsImage(node map[string]any) (Image, bool) {
	versions, ok := node["image_versions2"].(map[string]any)
	if !ok {
		return Image{}, false
	}
	candidates, ok := versions["candidates"].([]any)
	if !ok {
		return Image{}, false
	}
	var best Image
	for _, e := range candidates {
		c, ok := e.(map[string]any)
		if !ok {
			continue
		}
		u := stringOf(c["url"])
		if u == "" {
			continue
		}
		w, h := intOf(c["width"]), intOf(c["height"])
		if w*h > best.Width*best.Height {
			best = Image{URL: u, Width: w, Height: h}
		}
	}
	return best, best.URL != ""
}

// bestThreadsVideo picks the largest video of a node. Threads gives plain file
// addresses in "video_versions", so no manifest has to be unpicked.
func bestThreadsVideo(node map[string]any) (Video, bool) {
	list, ok := node["video_versions"].([]any)
	if !ok || len(list) == 0 {
		return Video{}, false
	}
	var best Video
	for _, e := range list {
		v, ok := e.(map[string]any)
		if !ok {
			continue
		}
		u := stringOf(v["url"])
		if u == "" {
			continue
		}
		w, h := intOf(v["width"]), intOf(v["height"])
		if w*h > best.Width*best.Height {
			best = Video{URL: u, Width: w, Height: h}
		}
	}
	if best.URL == "" {
		return Video{}, false
	}
	if poster, ok := bestThreadsImage(node); ok {
		best.Poster = poster.URL
	}
	return best, true
}

// stringOf reads a value that may be written as a string or as a number:
// Threads gives ids and times either way.
func stringOf(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case json.Number:
		return t.String()
	}
	return ""
}

// unixTime turns a "taken_at" (unix seconds) into a time. A missing or
// unreadable value gives the zero time, which leaves the post out.
func unixTime(v any) time.Time {
	s := stringOf(v)
	if s == "" {
		return time.Time{}
	}
	var secs int64
	if _, err := fmt.Sscanf(s, "%d", &secs); err != nil || secs <= 0 {
		return time.Time{}
	}
	return time.Unix(secs, 0).UTC()
}
