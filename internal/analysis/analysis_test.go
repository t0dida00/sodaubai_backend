package analysis

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"dramadar-backend/internal/classifier"
	"dramadar-backend/internal/db/dbtest"
	"dramadar-backend/internal/jev"
)

func TestOverlap(t *testing.T) {
	long := "Khách tố quán phở ở quận 3 tính 150 nghìn một tô, chủ quán còn lớn tiếng mắng khách trước mặt mọi người"
	for _, c := range []struct {
		name, a, b string
		min, max   float64
	}{
		{"same text", long, long, 1, 1},
		{"same text, other decoration", long, "‼️ " + strings.ToUpper(long) + " 😡😡", 1, 1},
		{"quoted whole inside a longer post", long, "Đọc mà tức: " + long + ". Mọi người nghĩ sao?", 0.85, 1},
		{"other story", long, "Sáng nay trên cầu Sài Gòn xảy ra va chạm giữa xe tải và ba xe máy, giao thông ùn tắc nhiều giờ", 0, 0.05},
		{"too short to compare, identical", "Dear Santa", "dear santa!", 1, 1},
		{"too short to compare, different", "Dear Santa", "Dear Santa ơi", 0, 0},
		{"empty", "", "", 0, 0},
	} {
		if got := Overlap(shingles(c.a), shingles(c.b)); got < c.min || got > c.max {
			t.Errorf("%s: overlap %.2f, want %.2f–%.2f", c.name, got, c.min, c.max)
		}
	}
}

func TestParseFields(t *testing.T) {
	text := "Khách tố quán Phở Bà Sáu ở quận 3, Sài Gòn tính 150k một tô, bà Nguyễn Thị Sáu còn mắng khách."
	// Wrapped in a code fence; an unknown topic, a repeated topic, a made-up name and a repeated name are dropped.
	answer := "```json\n" + `{"topics":["am-thuc","khong-co","tranh-cai","am-thuc"],"location":" Quận 3, TP.HCM ",
		"participants":["Phở Bà Sáu","bà Nguyễn Thị Sáu","Shark Bình","phở bà sáu",""]}` + "\n```"
	f, err := parseFields(answer, text)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(f.Topics))
	for i, topic := range f.Topics {
		ids[i] = topic.ID
	}
	if !slices.Equal(ids, []string{"am-thuc", "tranh-cai"}) || f.Topics[0].Label != "Ẩm thực" {
		t.Errorf("topics = %v", f.Topics)
	}
	if f.Location != "Quận 3, TP.HCM" {
		t.Errorf("location = %q", f.Location)
	}
	if !slices.Equal(f.Participants, []string{"Phở Bà Sáu", "bà Nguyễn Thị Sáu"}) {
		t.Errorf("participants = %v", f.Participants)
	}

	// No information: every field empty, none nil.
	f, err = parseFields(`{"topics":[],"location":"","participants":[]}`, text)
	if err != nil || len(f.Topics) != 0 || f.Location != "" || len(f.Participants) != 0 || f.Topics == nil || f.Participants == nil {
		t.Errorf("empty answer = %+v, %v", f, err)
	}
	// Missing keys are empty fields too; more than three topics are cut.
	f, _ = parseFields(`{"topics":["au-da","lua-dao","tranh-cai","hoc-duong"]}`, text)
	if len(f.Topics) != MaxTopics || f.Location != "" {
		t.Errorf("partial answer = %+v", f)
	}
	// A list where a text is expected (and the reverse) is still read; null is empty.
	f, err = parseFields(`{"topics":"am-thuc","location":["Quận 3","TP.HCM"],"participants":null}`, text)
	if err != nil || len(f.Topics) != 1 || f.Location != "Quận 3, TP.HCM" || len(f.Participants) != 0 {
		t.Errorf("loosely typed answer = %+v, %v", f, err)
	}
	if _, err := parseFields("Xin lỗi, tôi không thể", text); err == nil {
		t.Error("prose was accepted as an answer")
	}
}

func TestTopicsMatchTheSiteList(t *testing.T) {
	// Same ids, same order as post.Categories (and the frontend's lib/categories.ts).
	want := []string{"au-da", "lua-dao", "tranh-cai", "hoc-duong", "cu-dan", "mua-ban-online", "am-thuc", "du-lich",
		"luu-tru", "su-kien", "my-pham", "giao-thong", "bat-dong-san", "y-te", "viec-lam", "tai-chinh", "cong-nghe",
		"thu-cung", "tieng-on", "moi-truong", "giao-hang", "thoi-trang", "showbiz", "the-thao", "gia-dinh"}
	got := make([]string, len(Topics))
	for i, topic := range Topics {
		got[i] = topic.ID
		if !strings.Contains(fieldsPrompt, "- "+topic.ID+": ") {
			t.Errorf("topic %s is not in the prompt", topic.ID)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("topics = %v", got)
	}
}

// fakeModel answers the field agents by the post's text and the duplicate
// agent by whether both posts mention "phở"; it fails on "lỗi".
type fakeModel struct{ fields, reposts int }

func (f *fakeModel) Complete(_ context.Context, system, user string) (string, error) {
	if strings.Contains(user, "lỗi") {
		return "", errors.New("model down")
	}
	if system == repostPrompt {
		f.reposts++
		if strings.Count(user, "phở") >= 2 {
			return `{"repost": true}`, nil
		}
		return `{"repost": false}`, nil
	}
	f.fields++
	switch {
	case strings.Contains(user, "Phở Bà Sáu"):
		return `{"topics":["am-thuc","tranh-cai"],"location":"Quận 3, TP.HCM","participants":["Phở Bà Sáu","Người Không Có"]}`, nil
	case strings.Contains(user, "vô nghĩa"):
		return "không phải JSON", nil
	default:
		return `{"topics":[],"location":"","participants":[]}`, nil
	}
}

// fakeAsker answers the repost question with a fixed probability and keeps what it was asked.
type fakeAsker struct {
	yes   float64
	err   error
	state any
	asked map[string]jev.Question
}

func (f *fakeAsker) Ask(_ context.Context, state any, questions map[string]jev.Question) (map[string]jev.Answer, error) {
	f.state, f.asked = state, questions
	if f.err != nil {
		return nil, f.err
	}
	return map[string]jev.Answer{"repost": {Type: "noul", Noul: &f.yes}}, nil
}

func TestJevReposts(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		yes  float64
		want bool
	}{{0.92, true}, {classifier.Yes, true}, {0.5, false}, {0.1, false}} {
		ask := &fakeAsker{yes: c.yes}
		got, err := JevReposts{Client: ask}.Repost(ctx, "bài A", "bài B")
		if err != nil || got != c.want {
			t.Errorf("yes = %.2f: repost %v, %v; want %v", c.yes, got, err, c.want)
		}
		// Only the two texts are sent, with one yes/no question.
		if state, ok := ask.state.(map[string]string); !ok || len(state) != 2 || state["A"] != "bài A" || state["B"] != "bài B" {
			t.Errorf("state = %#v", ask.state)
		}
		if q, ok := ask.asked["repost"]; !ok || len(ask.asked) != 1 || q.Type != "noul" {
			t.Errorf("questions = %#v", ask.asked)
		}
	}
	// A failure stops the check: the post is left for a later pass, not called unique.
	if _, err := (JevReposts{Client: &fakeAsker{err: errors.New("rate limit")}}).Repost(ctx, "a", "b"); err == nil {
		t.Error("a Jev failure was swallowed")
	}
}

func TestRunOnce(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	exec(`INSERT INTO tracked_groups (id, name, url) VALUES ('g', 'Nhóm', 'https://example.com/g')`)
	minute := 0
	post := func(id, state, content string) {
		t.Helper()
		minute++
		exec(`INSERT INTO posts (id, group_id, external_id, url, state, posted_at, summary, content, content_hash,
		                         verify_status, ai_summary, search_folded)
		      VALUES ($1, 'g', $1, 'https://example.com/p', $2::post_state, $3, $4, $4, md5($4), 'unverified', '', 't')`,
			id, state, now.Add(time.Duration(minute-60)*time.Minute), content)
	}
	pho := "Khách tố quán Phở Bà Sáu ở quận 3 tính 150 nghìn một tô phở, chủ quán còn lớn tiếng mắng khách trước mặt mọi người"
	post("a-original", "draft", pho)
	post("b-copy", "draft", "‼️ "+pho+" 😡")
	// Half the wording is shared: the model is asked, and says it is the same story.
	post("c-reworded", "draft", "Khách tố quán Phở Bà Sáu ở quận 3 tính 150 nghìn một tô phở, dân mạng tranh cãi dữ dội về giá phở Sài Gòn bây giờ, có người bênh quán")
	post("d-other", "draft", "Sáng nay trên cầu xảy ra va chạm giữa xe tải và ba xe máy, giao thông ùn tắc nhiều giờ liền, chưa rõ nguyên nhân")
	post("e-nonsense", "draft", "Bài vô nghĩa mà mô hình trả lời không đúng định dạng, không ai hiểu nó nói về chuyện gì cả")
	// The same text posted 30 hours earlier is not a duplicate: only posts within DedupWindow are compared
	exec(`INSERT INTO posts (id, group_id, external_id, url, state, posted_at, summary, content, content_hash,
	                         verify_status, ai_summary, search_folded, dedup_checked_at, analyzed_at)
	      VALUES ('0-yesterday', 'g', '0-yesterday', 'https://example.com/p', 'published', $1, $2, $2, md5($2), 'unverified', '', 't', $1, $1)`,
		now.Add(-30*time.Hour), pho)
	show := func() string {
		t.Helper()
		var got string
		err := pool.QueryRow(ctx, `SELECT string_agg(id || '→' || coalesce(duplicate_of, CASE WHEN dedup_checked_at IS NULL THEN '?' ELSE '-' END)
			|| CASE WHEN analyzed_at IS NULL THEN '' ELSE '*' END, ' ' ORDER BY id) FROM posts`).Scan(&got)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	model := &fakeModel{}
	svc := NewService(pool, model, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.now = func() time.Time { return now }

	// Nothing happens while automation is off.
	exec(`INSERT INTO settings (key, value) VALUES ('automationEnabled', 'false')`)
	if res, err := svc.RunOnce(ctx); err != nil || res != (Result{}) || model.fields+model.reposts != 0 {
		t.Fatalf("automation off: %+v, %v", res, err)
	}
	exec(`UPDATE settings SET value = 'true' WHERE key = 'automationEnabled'`)

	res, err := svc.RunOnce(ctx)
	if err != nil || res != (Result{Checked: 5, Duplicates: 2, Analyzed: 3}) {
		t.Fatalf("first pass: %+v, %v", res, err)
	}
	// The earliest post is kept; the copy needs no model, the reworded one does; duplicates are not analyzed.
	if got, want := show(), "0-yesterday→-* a-original→-* b-copy→a-original c-reworded→a-original d-other→-* e-nonsense→-*"; got != want {
		t.Errorf("after the first pass:\n got %s\nwant %s", got, want)
	}
	if model.reposts != 1 || model.fields != 3 {
		t.Errorf("model asked %d times about reposts and %d times about fields, want 1 and 3", model.reposts, model.fields)
	}
	// A duplicate is removed: rejected at once by the system (and so deleted like any rejected post); the rest stay drafts.
	var states string
	if err := pool.QueryRow(ctx, `SELECT string_agg(id || '=' || state || CASE WHEN reviewed_at IS NULL THEN '' ELSE '!' END, ' ' ORDER BY id)
		FROM posts WHERE id IN ('a-original', 'b-copy', 'c-reworded', 'd-other')`).Scan(&states); err != nil {
		t.Fatal(err)
	}
	if want := "a-original=draft b-copy=rejected! c-reworded=rejected! d-other=draft"; states != want {
		t.Errorf("states = %s, want %s", states, want)
	}

	var location, search string
	var categories, tags, participants []string
	read := func(id string) {
		t.Helper()
		err := pool.QueryRow(ctx, `SELECT location, categories, tags, participants, search_folded FROM posts WHERE id = $1`, id).
			Scan(&location, &categories, &tags, &participants, &search)
		if err != nil {
			t.Fatal(err)
		}
	}
	// Topics become categories and their labels; the name the model made up is dropped; search covers the new fields.
	read("a-original")
	if location != "Quận 3, TP.HCM" || !slices.Equal(categories, []string{"am-thuc", "tranh-cai"}) ||
		!slices.Equal(tags, []string{"Ẩm thực", "Tranh cãi"}) || !slices.Equal(participants, []string{"Phở Bà Sáu"}) {
		t.Errorf("a-original: %q %v %v %v", location, categories, tags, participants)
	}
	if !strings.Contains(search, "quan 3") || !strings.Contains(search, "am thuc") {
		t.Errorf("search text = %q", search)
	}
	// No information, or an unreadable answer: every field stays empty.
	for _, id := range []string{"d-other", "e-nonsense"} {
		read(id)
		if location != "" || len(categories)+len(tags)+len(participants) != 0 {
			t.Errorf("%s: %q %v %v %v, want all empty", id, location, categories, tags, participants)
		}
	}

	// Nothing is asked twice.
	if res, err := svc.RunOnce(ctx); err != nil || res != (Result{}) || model.fields != 3 {
		t.Errorf("second pass: %+v, %v", res, err)
	}

	// What an editor already filled is kept; a model failure leaves the post for a later pass.
	post("f-edited", "draft", "Lại chuyện quán Phở Bà Sáu nhưng lần này là chuyện khác hẳn, quán bị phạt vì lấn chiếm vỉa hè để bàn ghế")
	exec(`UPDATE posts SET location = 'Hà Nội', categories = '{cu-dan}', tags = '{Cư dân}', dedup_checked_at = now() WHERE id = 'f-edited'`)
	post("g-fails", "draft", "bài gây lỗi cho mô hình, dài đủ để so sánh với các bài khác trong cơ sở dữ liệu hiện tại")
	exec(`UPDATE posts SET dedup_checked_at = now() WHERE id = 'g-fails'`)
	if res, err := svc.RunOnce(ctx); err == nil || res.Analyzed != 1 {
		t.Errorf("failing pass: %+v, %v", res, err)
	}
	read("f-edited")
	if location != "Hà Nội" || !slices.Equal(categories, []string{"cu-dan"}) || !slices.Equal(participants, []string{"Phở Bà Sáu"}) {
		t.Errorf("f-edited: %q %v %v", location, categories, participants)
	}
	if !strings.Contains(show(), "g-fails→-") || strings.Contains(show(), "g-fails→-*") {
		t.Errorf("after a failure: %s", show())
	}
}

func TestRunOnceAsksJevAboutLookAlikes(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO tracked_groups (id, name, url) VALUES ('g', 'Nhóm', 'https://example.com/g')`)
	for i, c := range []string{
		"Khách tố quán Phở Bà Sáu ở quận 3 tính 150 nghìn một tô phở, chủ quán còn lớn tiếng mắng khách trước mặt mọi người",
		"Khách tố quán Phở Bà Sáu ở quận 3 tính 150 nghìn một tô phở, dân mạng tranh cãi dữ dội về giá phở Sài Gòn bây giờ, có người bênh quán",
	} {
		exec(`INSERT INTO posts (id, group_id, external_id, url, state, posted_at, summary, content, content_hash,
		                         verify_status, ai_summary, search_folded)
		      VALUES ($1, 'g', $1, 'https://example.com/p', 'draft', $2, $3, $3, md5($3), 'unverified', '', 't')`,
			[]string{"a", "b"}[i], now.Add(time.Duration(i-60)*time.Minute), c)
	}
	model := &fakeModel{}
	svc := NewService(pool, model, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.now = func() time.Time { return now }
	ask := &fakeAsker{yes: 0.9}
	svc.Reposts = JevReposts{Client: ask}

	res, err := svc.RunOnce(ctx)
	if err != nil || res.Checked != 2 || res.Duplicates != 1 {
		t.Fatalf("pass: %+v, %v", res, err)
	}
	// Jev decided; the Hugging Face model was only asked about the fields of the kept post.
	if ask.asked == nil || model.reposts != 0 || model.fields != 1 {
		t.Errorf("jev asked: %v, model reposts %d, fields %d", ask.asked != nil, model.reposts, model.fields)
	}
	var dup *string
	if err := pool.QueryRow(ctx, `SELECT duplicate_of FROM posts WHERE id = 'b'`).Scan(&dup); err != nil || dup == nil || *dup != "a" {
		t.Errorf("b duplicate_of = %v, %v", dup, err)
	}
}

// Two copies half an hour apart are found even when midnight falls between
// them: the window is 24 hours, not the calendar day.
func TestDuplicatesAcrossMidnight(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Vietnam time: 23:50 and 00:20 the next day, with "now" just after
	midnight := time.Date(2026, 12, 9, 0, 0, 0, 0, time.FixedZone("ICT", 7*3600))
	exec(`INSERT INTO tracked_groups (id, name, url) VALUES ('g', 'Nhóm', 'https://example.com/g')`)
	post := func(id string, at time.Time, content string, checked bool) {
		t.Helper()
		var done any
		if checked {
			done = at
		}
		exec(`INSERT INTO posts (id, group_id, external_id, url, state, posted_at, summary, content, content_hash,
		                         verify_status, ai_summary, search_folded, dedup_checked_at)
		      VALUES ($1, 'g', $1, 'https://example.com/p', 'draft', $2, $3, $3, md5($3), 'unverified', '', 't', $4)`,
			id, at, content, done)
	}
	pho := "Khách tố quán Phở Bà Sáu ở quận 3 tính 150 nghìn một tô phở, chủ quán còn lớn tiếng mắng khách trước mặt mọi người"
	post("before-midnight", midnight.Add(-10*time.Minute), pho, true)
	post("after-midnight", midnight.Add(20*time.Minute), "‼️ "+pho+" 😡", false)

	svc := NewService(pool, &fakeModel{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.now = func() time.Time { return midnight.Add(time.Hour) }
	exec(`INSERT INTO settings (key, value) VALUES ('automationEnabled', 'true')`)
	if _, err := svc.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var original *string
	if err := pool.QueryRow(ctx, `SELECT duplicate_of FROM posts WHERE id = 'after-midnight'`).Scan(&original); err != nil {
		t.Fatal(err)
	}
	if original == nil || *original != "before-midnight" {
		t.Errorf("duplicate_of = %v, want before-midnight: a copy half an hour later must be found across midnight", original)
	}
}

func TestNearWindow(t *testing.T) {
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		gap  time.Duration
		want bool
	}{{0, true}, {time.Minute, true}, {DedupWindow - time.Second, true}, {DedupWindow, false}, {30 * time.Hour, false}} {
		if got := near(at.Add(c.gap), at); got != c.want {
			t.Errorf("near(+%s) = %v, want %v", c.gap, got, c.want)
		}
		if got := near(at.Add(-c.gap), at); got != c.want {
			t.Errorf("near(-%s) = %v, want %v", c.gap, got, c.want)
		}
	}
}
