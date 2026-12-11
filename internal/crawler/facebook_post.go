package crawler

import (
	"net/url"
	"regexp"
	"strings"
)

// FacebookIDPrefix marks the drafts read from a single Facebook post, as
// ThreadsIDPrefix marks the Threads ones. A crawled post keeps the feed's own
// id, so the prefix keeps a link an editor checked apart from it.
const FacebookIDPrefix = "fb-"

// FacebookLink is one Facebook post an editor asked to have read.
type FacebookLink struct {
	// URL is the address the browser opens, with the tracking query dropped.
	URL string
	// PostID is the post's own id on Facebook, which the page's JSON repeats.
	PostID string
	// Owner is the group, page or profile in the address; "" when the address
	// does not name one (a permalink by story id).
	Owner string
}

var (
	// "/<owner>/posts/<id>", the shape a shared post usually carries.
	fbPostPath = regexp.MustCompile(`^/([^/]{1,80})/posts/(?:pfbid[A-Za-z0-9]+|(\d{5,25}))/?$`)
	// A post inside a group, written either way: "/groups/<group>/posts/<id>"
	// and "/groups/<group>/permalink/<id>" are the same post.
	fbGroupPostPath = regexp.MustCompile(`^/groups/([^/]{1,80})/(?:posts|permalink)/(\d{5,25})/?$`)
	// "/permalink.php", "/story.php" and friends carry the id in the query.
	fbQueryPaths = map[string]bool{
		"/permalink.php": true, "/story.php": true, "/photo.php": true,
	}
	fbNumericID = regexp.MustCompile(`^\d{5,25}$`)
)

// ParseFacebookPostURL reads the address of one Facebook post and gives back
// the address to open and the post's id. It reports false for anything else,
// a feed or a profile included: those are a channel's job, not a check.
//
// The query is dropped from the address it returns, as it is for Threads: the
// tracking parameters say who shared the link, which is nobody's business
// here. The ids in the query ("story_fbid") are read before it is dropped.
func ParseFacebookPostURL(raw string) (FacebookLink, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return FacebookLink{}, false
	}
	if !facebookHosts[strings.ToLower(u.Hostname())] {
		return FacebookLink{}, false
	}
	path := u.Path
	if path != "/" {
		path = strings.TrimRight(path, "/")
	}

	// "/groups/<group>/posts/<id>"
	if m := fbGroupPostPath.FindStringSubmatch(path); m != nil {
		return FacebookLink{
			URL:    "https://www.facebook.com/groups/" + m[1] + "/posts/" + m[2] + "/",
			PostID: m[2],
			Owner:  m[1],
		}, true
	}
	// "/<owner>/posts/<id>"; a pfbid address hides the id, which the page still carries.
	if m := fbPostPath.FindStringSubmatch(path); m != nil && !reservedPaths[strings.ToLower(m[1])] {
		id := m[2]
		clean := "https://www.facebook.com" + path + "/"
		return FacebookLink{URL: clean, PostID: id, Owner: m[1]}, true
	}
	// "/permalink.php?story_fbid=<id>&id=<owner>" and the like
	if fbQueryPaths[strings.ToLower(path)] {
		q := u.Query()
		id := q.Get("story_fbid")
		if id == "" {
			id = q.Get("fbid")
		}
		if !fbNumericID.MatchString(id) {
			return FacebookLink{}, false
		}
		owner := q.Get("id")
		clean := "https://www.facebook.com" + path + "?story_fbid=" + id
		if owner != "" {
			clean += "&id=" + owner
		}
		return FacebookLink{URL: clean, PostID: id, Owner: owner}, true
	}
	return FacebookLink{}, false
}

// ExtractFacebookPost finds the one post an address pointed at, among
// everything the page loaded. A post page also carries other posts (the
// "more from this page" rail, the comments' own attachments), so taking the
// first one would store the wrong post.
//
// When the address carried the id (postID), only that post counts. A pfbid
// address does not carry one; the post the page is about is then the one with
// the most in it, which is the opened post rather than a rail thumbnail.
func ExtractFacebookPost(payloads []string, postID string) (Item, bool) {
	items := Extract(payloads)
	if len(items) == 0 {
		return Item{}, false
	}
	if postID != "" {
		for _, it := range items {
			if it.ExternalID == postID {
				return it, true
			}
		}
		return Item{}, false
	}
	// No id in the address: the fullest post is the one the page is about.
	best, bestScore := Item{}, -1
	for _, it := range items {
		score := len(it.Text) + 200*(len(it.Images)+len(it.Videos))
		if score > bestScore {
			best, bestScore = it, score
		}
	}
	return best, bestScore >= 0
}

// NeedsBot reports whether reading this link needs the account an editor
// chose. A Facebook post does: it is visible to some accounts and not others,
// so only a person can say which session should open it. A Threads post does
// not — any active account reads a public post the same way.
func (s *Service) NeedsBot(rawURL string) bool {
	return PlatformOf(rawURL) == "facebook"
}
