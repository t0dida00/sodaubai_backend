package crawler

import (
	"testing"
	"time"
)

// feedJSON mimics the shape of Facebook's feed data: nested "comet_sections",
// the same post id at several levels, a shared post and comments inside.
const feedJSON = `{"data":{"node":{"group_feed":{"edges":[
 {"node":{"__typename":"Story","post_id":"1001","comet_sections":{
   "actor_photo":{"story":{"actors":[{"__typename":"Page","id":"77","name":" Không Sợ Chó ","profile_url":"https://facebook.example/khongsocho","profile_picture":{"uri":"https://scontent.test.fbcdn.net/avatar.jpg"}}]}},
   "content":{"story":{"post_id":"1001","message":{"text":"  Quán ở Quận 3 tính tiền gấp đôi.\nMọi người cẩn thận.  "},
     "attachments":[{"styles":{"attachment":{"all_subattachments":{"nodes":[
       {"media":{"__typename":"Photo","id":"p1","image":{"uri":"https://scontent.test.fbcdn.net/s.jpg","width":320,"height":200},
                 "viewer_image":{"uri":"https://scontent.test.fbcdn.net/l.jpg","width":1280,"height":800}}},
       {"media":{"__typename":"Photo","id":"p1","image":{"uri":"https://scontent.test.fbcdn.net/dup.jpg","width":320,"height":200}}},
       {"media":{"__typename":"Photo","id":"p2","photo_image":{"uri":"https://scontent.test.fbcdn.net/2.jpg","width":600,"height":600}}}
     ]}}}}],
     "attached_story":{"post_id":"9999","actors":[{"name":"Người được chia sẻ"}],"message":{"text":"Bài được chia sẻ"},"creation_time":1700000000}}},
   "context_layout":{"story":{"comet_sections":{"metadata":[{"story":{"creation_time":1796560000}}]}}},
   "feedback":{"story":{"comments":[{"actors":[{"name":"Người bình luận"}],"message":{"text":"Một bình luận"},"creation_time":1796569999}]}}}}},
 {"node":{"__typename":"Story","post_id":"1002","message":{"text":"Bài cũ hơn"},"creation_time":1796550000}},
 {"node":{"__typename":"Story","post_id":"1003","creation_time":1796540000}},
 {"node":{"__typename":"Story","post_id":"not-a-number","message":{"text":"x"},"creation_time":1796540000}}
]}}}}`

func TestExtract(t *testing.T) {
	// A streamed response: two documents, the second repeating a post with only its text.
	stream := `{"data":{"node":{"post_id":"1004","creation_time":1796570000}}}` + "\n" +
		`{"data":{"node":{"post_id":"1004","message":{"text":"Bài mới nhất"}}}}`

	items := Extract([]string{feedJSON, "for (;;);" + stream, "not json", ""})

	if len(items) != 3 {
		t.Fatalf("got %d posts, want 3 (no text and non-numeric ids are left out): %+v", len(items), items)
	}
	// The author is the post's own first actor (not the shared post's, not a commenter's), name only; "" when not given.
	if items[1].Author != "Không Sợ Chó" || items[0].Author != "" || items[2].Author != "" {
		t.Errorf("authors = %q, %q, %q", items[0].Author, items[1].Author, items[2].Author)
	}
	ids := []string{items[0].ExternalID, items[1].ExternalID, items[2].ExternalID}
	if ids[0] != "1004" || ids[1] != "1001" || ids[2] != "1002" {
		t.Errorf("order = %v, want newest first", ids)
	}
	if items[0].Text != "Bài mới nhất" || !items[0].PostedAt.Equal(time.Unix(1796570000, 0)) {
		t.Errorf("merged post = %+v", items[0])
	}

	p := items[1]
	if p.Text != "Quán ở Quận 3 tính tiền gấp đôi.\nMọi người cẩn thận." {
		t.Errorf("text = %q, want the post's own text, trimmed, not the shared post or a comment", p.Text)
	}
	if !p.PostedAt.Equal(time.Unix(1796560000, 0)) {
		t.Errorf("postedAt = %v, want the post's time, not the shared post's or a comment's", p.PostedAt)
	}
	want := []Image{{"https://scontent.test.fbcdn.net/l.jpg", 1280, 800}, {"https://scontent.test.fbcdn.net/2.jpg", 600, 600}}
	if len(p.Images) != 2 || p.Images[0] != want[0] || p.Images[1] != want[1] {
		t.Errorf("images = %+v, want each photo once at its widest size", p.Images)
	}
}

func TestTitle(t *testing.T) {
	if got := Title("\n  Dòng   đầu tiên \nDòng hai"); got != "Dòng đầu tiên" {
		t.Errorf("Title = %q", got)
	}
	long := ""
	for range 40 {
		long += "tiếng "
	}
	got := []rune(Title(long))
	if len(got) > TitleLength+1 || got[len(got)-1] != '…' || got[len(got)-2] == ' ' {
		t.Errorf("long title = %q (%d runes)", string(got), len(got))
	}
}

func TestProfileDir(t *testing.T) {
	if dir, err := ProfileDir("/p", "fb/bot-1"); err != nil || dir != "/p/fb/bot-1" {
		t.Errorf("ProfileDir = %q, %v", dir, err)
	}
	for _, bad := range []string{"", "../x", "a/../../x", "/etc"} {
		if _, err := ProfileDir("/p", bad); err == nil {
			t.Errorf("ProfileDir(%q) should fail", bad)
		}
	}
}

func TestPostAndFeedURL(t *testing.T) {
	if got := postURL("https://www.facebook.com/groups/abc/?ref=x", "1001"); got != "https://www.facebook.com/groups/abc/posts/1001/" {
		t.Errorf("postURL = %q", got)
	}
	if got := feedURL("https://www.facebook.com/groups/abc"); got != "https://www.facebook.com/groups/abc?sorting_setting=CHRONOLOGICAL" {
		t.Errorf("feedURL = %q", got)
	}
}

func TestExtractVideos(t *testing.T) {
	feed := `{"data":{"node":{"post_id":"2001","message":{"text":"Có video"},"creation_time":1796560000,"attachments":[
	  {"media":{"__typename":"Video","id":"v1","original_width":720,"original_height":1280,
	            "videoDeliveryLegacyFields":{"browser_native_sd_url":"https://scontent.test.fbcdn.net/sd.mp4","browser_native_hd_url":"https://scontent.test.fbcdn.net/hd.mp4"},
	            "preferred_thumbnail":{"image":{"uri":"https://scontent.test.fbcdn.net/poster.jpg"}}}},
	  {"media":{"__typename":"Video","id":"v1","playable_url":"https://scontent.test.fbcdn.net/again.mp4"}},
	  {"media":{"__typename":"Video","id":"v2","thumbnailImage":{"uri":"https://scontent.test.fbcdn.net/p2.jpg"},
	            "videoDeliveryResponseFragment":{"videoDeliveryResponseResult":{"progressive_urls":[
	              {"progressive_url":"https://scontent.test.fbcdn.net/v2-sd.mp4","metadata":{"quality":"SD"}},
	              {"progressive_url":"https://scontent.test.fbcdn.net/v2-hd.mp4","metadata":{"quality":"HD"}}]}}}},
	  {"media":{"__typename":"Video","id":"v3","dash_manifest":"<MPD/>"}}
	]}}}`
	items := Extract([]string{feed})
	if len(items) != 1 {
		t.Fatalf("got %d posts, want 1", len(items))
	}
	want := []Video{
		{URL: "https://scontent.test.fbcdn.net/hd.mp4", Poster: "https://scontent.test.fbcdn.net/poster.jpg", Width: 720, Height: 1280},
		// No size given: the default; a video offered only as a segmented stream (v3) is left out
		{URL: "https://scontent.test.fbcdn.net/v2-hd.mp4", Poster: "https://scontent.test.fbcdn.net/p2.jpg", Width: DefaultVideoWidth, Height: DefaultVideoHeight},
	}
	got := items[0].Videos
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("videos = %+v, want %+v", got, want)
	}
}
