package crawler

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"dramadar-backend/internal/db/sqlc"
)

func TestParseFacebookPostURLReadsThePostsItCanOpen(t *testing.T) {
	cases := []struct {
		name, raw, wantURL, wantID, wantOwner string
	}{
		{
			name:    "a post in a group",
			raw:     "https://www.facebook.com/groups/dangquan/posts/1234567890/",
			wantURL: "https://www.facebook.com/groups/dangquan/posts/1234567890/",
			wantID:  "1234567890", wantOwner: "dangquan",
		},
		{
			name:    "a post in a group written as a permalink",
			raw:     "https://www.facebook.com/groups/1025915464999352/permalink/2269808937276659/",
			wantURL: "https://www.facebook.com/groups/1025915464999352/posts/2269808937276659/",
			wantID:  "2269808937276659", wantOwner: "1025915464999352",
		},
		{
			name:    "a page's own post",
			raw:     "https://www.facebook.com/someshop/posts/9876543210",
			wantURL: "https://www.facebook.com/someshop/posts/9876543210/",
			wantID:  "9876543210", wantOwner: "someshop",
		},
		{
			name:    "the tracking query is dropped",
			raw:     "https://www.facebook.com/groups/a/posts/1234567890/?sfnsn=mo&ref=share",
			wantURL: "https://www.facebook.com/groups/a/posts/1234567890/",
			wantID:  "1234567890", wantOwner: "a",
		},
		{
			name:    "a permalink carries the id in the query",
			raw:     "https://www.facebook.com/permalink.php?story_fbid=1234567890&id=555",
			wantURL: "https://www.facebook.com/permalink.php?story_fbid=1234567890&id=555",
			wantID:  "1234567890", wantOwner: "555",
		},
		{
			name:    "m.facebook.com is the same post",
			raw:     "https://m.facebook.com/groups/a/posts/1234567890/",
			wantURL: "https://www.facebook.com/groups/a/posts/1234567890/",
			wantID:  "1234567890", wantOwner: "a",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := ParseFacebookPostURL(c.raw)
			if !ok {
				t.Fatalf("ParseFacebookPostURL(%q) said it could not read it", c.raw)
			}
			if got.URL != c.wantURL {
				t.Errorf("URL = %q, want %q", got.URL, c.wantURL)
			}
			if got.PostID != c.wantID {
				t.Errorf("PostID = %q, want %q", got.PostID, c.wantID)
			}
			if got.Owner != c.wantOwner {
				t.Errorf("Owner = %q, want %q", got.Owner, c.wantOwner)
			}
		})
	}
}

// A pfbid address hides the post's id; the address still opens, and the page
// itself carries the id.
func TestParseFacebookPostURLTakesAPfbidAddress(t *testing.T) {
	got, ok := ParseFacebookPostURL("https://www.facebook.com/someshop/posts/pfbid02AbCdEfGh123")
	if !ok {
		t.Fatal("want a pfbid post read as a post")
	}
	if got.PostID != "" {
		t.Errorf("PostID = %q, want it empty: the address does not carry the id", got.PostID)
	}
	if got.Owner != "someshop" {
		t.Errorf("Owner = %q, want the page", got.Owner)
	}
}

// Anything that is not one post must be refused: a feed, a profile, another
// site, or an address that only looks like a post.
func TestParseFacebookPostURLRefusesWhatIsNotAPost(t *testing.T) {
	for _, raw := range []string{
		"https://www.facebook.com/groups/dangquan",
		"https://www.facebook.com/groups/dangquan/",
		"https://www.facebook.com/someshop",
		"https://www.facebook.com/profile.php?id=555",
		"https://www.threads.com/@a/post/ABC12345",
		"https://example.com/groups/a/posts/1",
		"https://www.facebook.com/permalink.php?story_fbid=abc&id=1",
		"https://www.facebook.com/permalink.php",
		"javascript:alert(1)",
		"",
	} {
		if _, ok := ParseFacebookPostURL(raw); ok {
			t.Errorf("ParseFacebookPostURL(%q) was taken as one post", raw)
		}
	}
}

// A post page carries more than the post it is about (a "more from this page"
// rail, the comments' attachments), so the id in the address decides which one
// is stored. Taking the first would store the wrong post.
func TestExtractFacebookPostTakesTheOneTheAddressNames(t *testing.T) {
	it, ok := ExtractFacebookPost([]string{feedJSON}, "1002")
	if !ok {
		t.Fatal("want the post the address names")
	}
	if it.ExternalID != "1002" || it.Text != "Bài cũ hơn" {
		t.Errorf("got %q / %q, want the post the address names", it.ExternalID, it.Text)
	}
}

// A post the page does not carry must say so, rather than storing another one.
func TestExtractFacebookPostRefusesWhenItsPostIsMissing(t *testing.T) {
	if _, ok := ExtractFacebookPost([]string{feedJSON}, "4242"); ok {
		t.Error("want no post: the page does not carry the one the address names")
	}
	if _, ok := ExtractFacebookPost([]string{"not json"}, "1001"); ok {
		t.Error("want no post from a page with no data in it")
	}
}

// A pfbid address carries no id, so the fullest post on the page is the one it
// is about: a rail thumbnail has far less in it.
func TestExtractFacebookPostFallsBackToTheFullestPost(t *testing.T) {
	it, ok := ExtractFacebookPost([]string{feedJSON}, "")
	if !ok {
		t.Fatal("want a post chosen without an id")
	}
	if it.ExternalID != "1001" {
		t.Errorf("ExternalID = %q, want the post with the most in it", it.ExternalID)
	}
}

// The owner comes from a link anyone may suggest through the public form, and
// it goes into an ILIKE pattern. Left unescaped, "%" is that pattern's own
// wildcard: an owner of "%" matched the first tracked channel, so a suggested
// post was filed under a real channel and took its name on the public site.
func TestFindChannelByOwnerTreatsWildcardsAsText(t *testing.T) {
	pool, ctx := setup(t)
	q := sqlc.New(pool)

	// A genuine owner still finds its channel
	got, err := q.FindChannelByOwner(ctx, "a")
	if err != nil {
		t.Fatalf("FindChannelByOwner(%q): %v", "a", err)
	}
	if got != "nhom-a" {
		t.Errorf("owner %q found channel %q, want nhom-a", "a", got)
	}

	// A pattern must match nothing: it is a name, not a search
	for _, owner := range []string{"%", "_", "%a%", "nhom_a"} {
		if got, err := q.FindChannelByOwner(ctx, owner); err == nil {
			t.Errorf("owner %q matched channel %q, want no channel: it names none", owner, got)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("owner %q: %v", owner, err)
		}
	}
}
