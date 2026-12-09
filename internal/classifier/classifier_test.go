package classifier

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"dramadar-backend/internal/db/dbtest"
	"dramadar-backend/internal/jev"
)

func TestRelevance(t *testing.T) {
	for _, c := range []struct {
		drama, news, vietnam float64
		want                 string
	}{
		// Drama or news, about Vietnamese people or in Vietnam
		{0.95, 0.05, 0.9, Relevant},
		{0.05, 0.7, 0.7, Relevant},
		{0.9, 0.9, 1, Relevant},
		// Neither drama nor news, wherever it is
		{0.1, 0.3, 0.95, Irrelevant},
		{0, 0, 0, Irrelevant},
		// Drama or news that does not concern Vietnam
		{0.95, 0.9, 0.3, Irrelevant},
		{0.5, 0.5, 0.1, Irrelevant},
		// Not sure about one of the two
		{0.5, 0.1, 0.9, Unknown},
		{0.31, 0.69, 0.9, Unknown},
		{0.95, 0.05, 0.5, Unknown},
	} {
		if got := (Verdict{Drama: c.drama, News: c.news, Vietnam: c.vietnam}).Relevance(); got != c.want {
			t.Errorf("drama %.2f, news %.2f, vietnam %.2f = %s, want %s", c.drama, c.news, c.vietnam, got, c.want)
		}
	}
}

func TestText(t *testing.T) {
	if got := Text("Dòng đầu", "Dòng đầu\nDòng hai"); got != "Dòng đầu\nDòng hai" {
		t.Errorf("crawled post = %q", got)
	}
	if got := Text("Dòng đầu rất dà…", "Dòng đầu rất dài\nDòng hai"); got != "Dòng đầu rất dài\nDòng hai" {
		t.Errorf("cut title = %q", got)
	}
	if got := Text("Tiêu đề biên tập viên đặt", "Nội dung"); got != "Tiêu đề biên tập viên đặt\n\nNội dung" {
		t.Errorf("manual post = %q", got)
	}
	if got := Text("", strings.Repeat("ă", MaxRunes+10)); len([]rune(got)) != MaxRunes {
		t.Errorf("long text has %d runes", len([]rune(got)))
	}
}

// fakeAsker answers every Noul question with the probability set for its name.
type fakeAsker struct {
	yes   map[string]float64
	state any
	err   error
}

func (f *fakeAsker) Ask(_ context.Context, state any, questions map[string]jev.Question) (map[string]jev.Answer, error) {
	f.state = state
	if f.err != nil {
		return nil, f.err
	}
	answers := map[string]jev.Answer{}
	for name := range questions {
		p := f.yes[name]
		answers[name] = jev.Answer{Type: "noul", Noul: &p}
	}
	return answers, nil
}

func TestJevJudge(t *testing.T) {
	ask := &fakeAsker{yes: map[string]float64{"drama": 0.91, "news": 0.12, "vietnam": 0.88}}
	v, err := Jev{Client: ask}.Judge(context.Background(), "Khách tố quán ăn chặt chém")
	if err != nil || v != (Verdict{Drama: 0.91, News: 0.12, Vietnam: 0.88}) {
		t.Fatalf("verdict = %+v, %v", v, err)
	}
	// Only the text is sent.
	if ask.state != "Khách tố quán ăn chặt chém" {
		t.Errorf("state = %v", ask.state)
	}
	ask.err = errors.New("model down")
	if _, err := (Jev{Client: ask}).Judge(context.Background(), "x"); err == nil {
		t.Error("a failed request gave a verdict")
	}
}

// fakeJudge answers by the post's text and fails on "lỗi".
type fakeJudge struct{ asked []string }

func (f *fakeJudge) Judge(_ context.Context, text string) (Verdict, error) {
	f.asked = append(f.asked, text)
	switch {
	case strings.Contains(text, "lỗi"):
		return Verdict{}, errors.New("model down")
	case strings.Contains(text, "tố"):
		return Verdict{Drama: 0.95, Vietnam: 0.9}, nil
	case strings.Contains(text, "khuyến mãi"):
		return Verdict{Drama: 0.02, News: 0.05, Vietnam: 0.9}, nil
	default:
		return Verdict{Drama: 0.5, News: 0.4, Vietnam: 0.9}, nil
	}
}

func TestRunOnceLabelsUnjudgedDrafts(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO tracked_groups (id, name, url) VALUES ('g', 'Nhóm', 'https://example.com/g')`)
	post := func(id, state, content string) {
		t.Helper()
		exec(`INSERT INTO posts (id, group_id, external_id, url, state, posted_at, summary, content, content_hash,
		                         verify_status, ai_summary, search_folded)
		      VALUES ($1, 'g', $1, 'https://example.com/p', $2::post_state, now(), $3, $3, 'h', 'unverified', '', 't')`,
			id, state, content)
	}
	post("a-drama", "draft", "Khách tố quán ăn")
	post("b-ad", "draft", "Tuần lễ khuyến mãi")
	post("c-unsure", "draft", "Hôm nay trời đẹp")
	post("d-published", "published", "Khách tố spa")
	relevance := func() string {
		t.Helper()
		var got string
		err := pool.QueryRow(ctx, `SELECT string_agg(id || '=' || relevance || CASE WHEN relevance_checked_at IS NULL THEN '' ELSE '*' END, ' ' ORDER BY id) FROM posts`).Scan(&got)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// Nothing is judged while automation is off in the settings.
	exec(`INSERT INTO settings (key, value) VALUES ('automationEnabled', 'false') ON CONFLICT (key) DO UPDATE SET value = 'false'`)
	judge := &fakeJudge{}
	svc := NewService(pool, judge, logger)
	if n, err := svc.RunOnce(ctx); n != 0 || err != nil || len(judge.asked) != 0 {
		t.Fatalf("automation off: %d, %v, asked %v", n, err, judge.asked)
	}
	exec(`UPDATE settings SET value = 'true' WHERE key = 'automationEnabled'`)

	// Drafts only; an unsure verdict is stored as judged "unknown" and not asked again.
	if n, err := svc.RunOnce(ctx); n != 3 || err != nil {
		t.Fatalf("first pass: %d, %v", n, err)
	}
	if got, want := relevance(), "a-drama=relevant* b-ad=irrelevant* c-unsure=unknown* d-published=unknown"; got != want {
		t.Errorf("relevance = %s, want %s", got, want)
	}
	if n, err := svc.RunOnce(ctx); n != 0 || err != nil || len(judge.asked) != 3 {
		t.Errorf("second pass: %d, %v, asked %d times", n, err, len(judge.asked))
	}

	// A failure stops the pass; the post stays unjudged for a later one.
	post("e-fails", "draft", "bài gây lỗi")
	post("f-after", "draft", "Khách tố tiệm vàng")
	if n, err := svc.RunOnce(ctx); n != 0 || err == nil {
		t.Errorf("failing pass: %d, %v", n, err)
	}
	if got := relevance(); !strings.Contains(got, "e-fails=unknown f-after=unknown") {
		t.Errorf("after a failure: %s", got)
	}
}
