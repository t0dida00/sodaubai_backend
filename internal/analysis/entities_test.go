package analysis

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"dramadar-backend/internal/db/dbtest"
)

func TestSameName(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"Lưu Thị Nhi", "lưu thị nhi", true},
		{"LTN", "Lưu Thị Nhi", true},
		{"L.T.N", "Lưu Thị Nhi", true},
		{"Lưu T. N.", "Lưu Thị Nhi", true},
		{"chị Lưu Thị Nhi", "Lưu Thị Nhi", true},
		{"bé LTN", "Lưu Thị Nhi", true},
		{"Luu Thi Nhi", "Lưu Thị Nhi", true},
		{"Spa mẫu K", "spa mau k", true},
		{"LTN", "Lê Thanh Nam", true}, // initials alone cannot tell them apart: the place and the judge do
		{"LTN", "Lưu Thị Ngọc Nhi", false},
		{"NVA", "Lưu Thị Nhi", false},
		{"Nhi", "Lưu Thị Nhi", false},
		{"A", "An", false},
		{"ltn", "Lưu Thị Nhi", false}, // lower-case "ltn" is a word, not initials
		{"", "", false},
	} {
		if got := SameName(c.a, c.b); got != c.want {
			t.Errorf("SameName(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestSamePlace(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"Sài Gòn", "TP.HCM", true},
		{"Quận 3, TP.HCM", "Sài Gòn", true},
		{"Quận 3", "Quận 3, TP.HCM", true},
		{"Hồ Chí Minh", "thành phố Hồ Chí Minh", true},
		{"tỉnh Phú Thọ", "Phú Thọ", true},
		{"Hà Nội", "HN", true},
		{"Hà Nội", "Sài Gòn", false},
		{"Quận 1, Hà Nội", "Quận 3, TP.HCM", false},
		{"", "Sài Gòn", false},
	} {
		if got := SamePlace(c.a, c.b); got != c.want {
			t.Errorf("SamePlace(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// entityModel answers the field agents with the participants and place each text gives.
type entityModel struct{}

func (entityModel) Complete(_ context.Context, _ string, user string) (string, error) {
	switch {
	case strings.Contains(user, "Hà Nội"):
		return `{"topics":[],"location":"Hà Nội","participants":["Lưu Thị Nhi"]}`, nil
	case strings.Contains(user, "LTN"):
		return `{"topics":[],"location":"Sài Gòn","participants":["LTN"]}`, nil
	case strings.Contains(user, "Lưu Thị Nhi"):
		return `{"topics":[],"location":"Quận 3, TP.HCM","participants":["Lưu Thị Nhi"]}`, nil
	}
	return `{"topics":[],"location":"","participants":[]}`, nil
}

func TestSameStoryByWhoAndWhere(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	exec(`INSERT INTO tracked_groups (id, name, url) VALUES ('g', 'Nhóm', 'https://example.com/g')`)
	post := func(id string, minute int, content string) {
		t.Helper()
		exec(`INSERT INTO posts (id, group_id, external_id, url, state, posted_at, summary, content, content_hash,
		                         verify_status, ai_summary, search_folded)
		      VALUES ($1, 'g', $1, 'https://example.com/p', 'draft', $2, $3, $3, md5($3), 'unverified', '', 't')`,
			id, now.Add(time.Duration(minute)*time.Minute), content)
	}
	// The same story told twice in other words: initials in one, the full name in the other, the same city
	post("a-initials", 1, "Mẹ bé LTN ở Sài Gòn bị tố bỏ mặc con nhỏ cả ngày trong phòng trọ, hàng xóm phải gọi công an")
	post("b-full-name", 2, "Hàng xóm kể chuyện Lưu Thị Nhi khoá trái cửa để đứa bé một mình từ sáng tới tối, công an phường đã tới")
	// The same name in another city: not the same story
	post("c-other-city", 3, "Ở Hà Nội cũng có người tên Lưu Thị Nhi mở tiệm bánh mì bị tố bán hàng quá hạn sử dụng")

	svc := NewService(pool, entityModel{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.now = func() time.Time { return now }
	ask := &fakeAsker{yes: 0.9}
	svc.Reposts = JevReposts{Client: ask}

	res, err := svc.RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Checked != 3 || res.Analyzed != 3 || res.Duplicates != 1 {
		var dump string
		_ = pool.QueryRow(ctx, `SELECT string_agg(id || '=' || state || coalesce('→' || duplicate_of, ''), ' ' ORDER BY id) FROM posts`).Scan(&dump)
		t.Fatalf("pass = %+v; want 3 checked, 3 analyzed, 1 duplicate (%s)", res, dump)
	}
	var got string
	if err := pool.QueryRow(ctx, `SELECT string_agg(id || '=' || state || coalesce('→' || duplicate_of, ''), ' ' ORDER BY id) FROM posts`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "a-initials=draft b-full-name=rejected→a-initials c-other-city=draft"; got != want {
		t.Errorf("posts = %s, want %s", got, want)
	}

	// When the judge says it is another story, nothing is removed.
	exec(`UPDATE posts SET state = 'draft', duplicate_of = NULL, analyzed_at = NULL, participants = '{}', location = '' WHERE id = 'b-full-name'`)
	ask.yes = 0.2
	if res, err := svc.RunOnce(ctx); err != nil || res.Duplicates != 0 || res.Analyzed != 1 {
		t.Errorf("second pass = %+v, %v; want the post analyzed and kept", res, err)
	}
}
