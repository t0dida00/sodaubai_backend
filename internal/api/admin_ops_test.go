package api

import (
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"dramadar-backend/internal/automation"
	"dramadar-backend/internal/bot"
	"dramadar-backend/internal/channel"
	"dramadar-backend/internal/dashboard"
	"dramadar-backend/internal/group"
	"dramadar-backend/internal/newssource"
	"dramadar-backend/internal/review"
	"dramadar-backend/internal/setting"
)

func TestAdminRoutesNeedLogin(t *testing.T) {
	base := newAdminServer(t).URL + Prefix
	for _, path := range []string{"/admin/dashboard", "/admin/channels", "/admin/news-sources", "/admin/bots", "/admin/automation", "/admin/settings", "/admin/monitor/crawls", "/admin/monitor/activity"} {
		if status := call(t, http.MethodGet, base+path, "", nil, nil); status != http.StatusUnauthorized {
			t.Errorf("GET %s without session = %d, want 401", path, status)
		}
	}
}

func TestAdminDashboard(t *testing.T) {
	base := newAdminServer(t).URL + Prefix
	token := login(t, base)

	// One more search on top of the seeded ones; too-short keywords are ignored
	for _, q := range []string{"  Lừa   ĐẢO ", "x"} {
		if status := call(t, http.MethodPost, base+"/search-log", "", map[string]string{"q": q}, nil); status != http.StatusNoContent {
			t.Fatalf("search-log %q = %d", q, status)
		}
	}

	// Three views of a published post (from this machine: every view counts), and one of a draft, which is not counted
	var list struct {
		Items []struct {
			ID       string `json:"id"`
			Location string `json:"location"`
			Subject  *struct {
				Name string `json:"name"`
			} `json:"subject"`
		} `json:"items"`
	}
	if status := call(t, http.MethodGet, base+"/posts?range=all", "", nil, &list); status != http.StatusOK || len(list.Items) == 0 {
		t.Fatalf("posts = %d, %d items", status, len(list.Items))
	}
	viewed := list.Items[0]
	for _, id := range []string{viewed.ID, viewed.ID, viewed.ID, "d1"} {
		if status := call(t, http.MethodPost, base+"/posts/"+id+"/view", "", nil, nil); status != http.StatusNoContent {
			t.Fatalf("view %s = %d", id, status)
		}
	}

	var o dashboard.Overview
	if status := call(t, http.MethodGet, base+"/admin/dashboard", token, nil, &o); status != http.StatusOK {
		t.Fatalf("dashboard = %d", status)
	}
	if o.Posts["draft"] != 4 || o.Posts["published"] != 38 || o.Posts["total"] != 43 {
		t.Errorf("post counts = %v", o.Posts)
	}
	if len(o.ReviewQueue) != 4 || o.ReviewQueue[0].ID != "d1" {
		t.Errorf("review queue = %+v", o.ReviewQueue)
	}
	if o.Channels != (dashboard.ChannelCounts{Active: 5, Total: 5}) {
		t.Errorf("channels = %+v", o.Channels)
	}
	if o.Bots[bot.StatusCheckpoint] != 1 || o.Bots[bot.StatusActive] != 1 || o.Bots[bot.StatusPaused] != 1 {
		t.Errorf("bots = %v", o.Bots)
	}
	if o.Workers != (dashboard.WorkerCounts{Online: 0, Total: 2}) {
		t.Errorf("workers = %+v (seeded heartbeats are 95 minutes old)", o.Workers)
	}
	// Hot keywords: the subject of the viewed post (its first name), with its 3 views; places are not keywords
	keywords := map[string]int{}
	for _, k := range o.HotKeywords {
		keywords[k.Keyword] = k.Views
	}
	if viewed.Subject == nil {
		if len(o.HotKeywords) != 0 {
			t.Errorf("hot keywords = %+v, want none: the viewed post has no subject", o.HotKeywords)
		}
	} else if first := strings.TrimSpace(strings.Split(viewed.Subject.Name, ",")[0]); keywords[first] != 3 {
		t.Errorf("hot keywords = %+v, want %q with 3 views", o.HotKeywords, first)
	}
	if viewed.Location != "" && keywords[viewed.Location] != 0 {
		t.Errorf("hot keywords = %+v: a place was counted", o.HotKeywords)
	}
	if len(o.HotTopics) == 0 || len(o.HotTags) == 0 {
		t.Errorf("hot topics %v / tags %v are empty", o.HotTopics, o.HotTags)
	}

	// Daily activity: 14 days ending on the server's "today" (the seeded LastUpdated, 2026-12-06 in Vietnam);
	// every seeded search is within 72 hours of it. The extra search above is stamped with the real clock.
	if len(o.Trend) != dashboard.TrendDays || o.Trend[len(o.Trend)-1].Date != "2026-12-06" {
		t.Fatalf("trend = %+v", o.Trend)
	}
	searches, published := 0, 0
	for _, d := range o.Trend {
		searches += d.Searches
		published += d.Published
	}
	if searches < 123 || published == 0 || published > 38 {
		t.Errorf("trend totals: searches %d (want ≥ 123 seeded), published %d", searches, published)
	}
}

func TestAdminChannels(t *testing.T) {
	srv := newAdminServer(t)
	base := srv.URL + Prefix
	token := login(t, base)

	in := channel.Input{Name: "Hội Review Cần Thơ", URL: "https://facebook.com/groups/review-can-tho", CrawlIntervalMinutes: 30}
	var created map[string]string
	if status := call(t, http.MethodPost, base+"/admin/channels", token, in, &created); status != http.StatusOK || created["id"] != "hoi-review-can-tho" {
		t.Fatalf("create = %d %v", status, created)
	}
	if status := call(t, http.MethodPost, base+"/admin/channels", token, in, nil); status != http.StatusConflict {
		t.Errorf("duplicate name = %d, want 409", status)
	}
	in.CrawlIntervalMinutes = 1
	if status := call(t, http.MethodPost, base+"/admin/channels", token, in, nil); status != http.StatusUnprocessableEntity {
		t.Errorf("bad interval = %d, want 422", status)
	}

	// Pausing a channel hides it from the public group list
	pause := channel.Input{Name: "Review Sài Gòn", URL: "https://facebook.com/groups/reviewsaigon", Members: 1, CrawlIntervalMinutes: 60, Active: false}
	if status := call(t, http.MethodPut, base+"/admin/channels/review-sai-gon", token, pause, nil); status != http.StatusOK {
		t.Fatalf("pause = %d", status)
	}
	if status := call(t, http.MethodPut, base+"/admin/channels/khong-co", token, pause, nil); status != http.StatusNotFound {
		t.Errorf("unknown channel = %d, want 404", status)
	}

	// A channel is read by one crawler account, which must exist
	var bots []bot.Account
	call(t, http.MethodGet, base+"/admin/bots", token, nil, &bots)
	unknown := int64(999999)
	pause.BotID = &unknown
	if status := call(t, http.MethodPut, base+"/admin/channels/review-sai-gon", token, pause, nil); status != http.StatusUnprocessableEntity {
		t.Errorf("unknown bot = %d, want 422", status)
	}
	pause.BotID = &bots[0].ID
	if status := call(t, http.MethodPut, base+"/admin/channels/review-sai-gon", token, pause, nil); status != http.StatusOK {
		t.Fatalf("assign bot = %d", status)
	}

	var list []channel.Channel
	call(t, http.MethodGet, base+"/admin/channels", token, nil, &list)
	if j := slices.IndexFunc(list, func(c channel.Channel) bool { return c.ID == "review-sai-gon" }); j < 0 || list[j].Bot == nil || list[j].Bot.Label != bots[0].Label {
		t.Errorf("assigned bot not listed: %+v", list)
	}
	if j := slices.IndexFunc(list, func(c channel.Channel) bool { return c.ID == "hoi-review-can-tho" }); j < 0 || list[j].Bot != nil {
		t.Errorf("new channel should have no bot: %+v", list)
	}
	i := slices.IndexFunc(list, func(c channel.Channel) bool { return c.ID == "review-sai-gon" })
	// Six Facebook channels and the one standing for Threads, which posts read from a
	// Threads link belong to (migration 00027): it is listed like any other channel.
	if len(list) != 7 || i < 0 || list[i].Active || list[i].Posts.Total == 0 {
		t.Errorf("channel list = %+v", list)
	}
	var meta group.MetaResponse
	call(t, http.MethodGet, base+"/meta", "", nil, &meta)
	if slices.ContainsFunc(meta.Groups, func(g group.TrackedGroup) bool { return g.ID == "review-sai-gon" }) {
		t.Error("paused channel still listed publicly")
	}
}

func TestAdminNewsSources(t *testing.T) {
	base := newAdminServer(t).URL + Prefix
	token := login(t, base)

	var list []newssource.Source
	if status := call(t, http.MethodGet, base+"/admin/news-sources", token, nil, &list); status != http.StatusOK || len(list) != 0 {
		t.Fatalf("empty list = %d %+v", status, list)
	}

	// The seeded verified links are on example.com; a full address is reduced to the domain
	in := newssource.Input{Name: "Báo mẫu", Domain: "https://www.Example.com/bao-mau", Active: true}
	var created map[string]int64
	if status := call(t, http.MethodPost, base+"/admin/news-sources", token, in, &created); status != http.StatusOK || created["id"] == 0 {
		t.Fatalf("create = %d %v", status, created)
	}
	if status := call(t, http.MethodPost, base+"/admin/news-sources", token, newssource.Input{Name: "báo MẪU", Domain: "other.vn"}, nil); status != http.StatusConflict {
		t.Errorf("duplicate name = %d, want 409", status)
	}
	if status := call(t, http.MethodPost, base+"/admin/news-sources", token, newssource.Input{Name: "Khác", Domain: "example.com"}, nil); status != http.StatusConflict {
		t.Errorf("duplicate domain = %d, want 409", status)
	}
	if status := call(t, http.MethodPost, base+"/admin/news-sources", token, newssource.Input{Name: "Khác", Domain: "localhost"}, nil); status != http.StatusUnprocessableEntity {
		t.Errorf("bad domain = %d, want 422", status)
	}
	var second map[string]int64
	if status := call(t, http.MethodPost, base+"/admin/news-sources", token, newssource.Input{Name: "Báo khác", Domain: "bao-khac.vn", Active: true}, &second); status != http.StatusOK {
		t.Fatalf("create second = %d", status)
	}

	id := strconv.FormatInt(created["id"], 10)
	pause := newssource.Input{Name: "Báo mẫu", Domain: "example.com", Active: false}
	if status := call(t, http.MethodPut, base+"/admin/news-sources/"+id, token, pause, nil); status != http.StatusOK {
		t.Fatalf("pause = %d", status)
	}
	if status := call(t, http.MethodPut, base+"/admin/news-sources/999999", token, pause, nil); status != http.StatusNotFound {
		t.Errorf("unknown source = %d, want 404", status)
	}
	if status := call(t, http.MethodPut, base+"/admin/news-sources/"+id, token, newssource.Input{Name: "Báo khác", Domain: "example.com"}, nil); status != http.StatusConflict {
		t.Errorf("rename to a taken name = %d, want 409", status)
	}

	call(t, http.MethodGet, base+"/admin/news-sources", token, nil, &list)
	if len(list) != 2 || list[0].Name != "Báo khác" || list[1].Active || list[1].Domain != "example.com" || list[1].Links == 0 || list[0].Links != 0 {
		t.Errorf("list = %+v (active first, links counted by domain)", list)
	}
}

func TestAdminBots(t *testing.T) {
	base := newAdminServer(t).URL + Prefix
	token := login(t, base)

	cookie := bot.Input{Label: "Bot mới", SecretRef: "c_user=1; xs=secret"}
	if status := call(t, http.MethodPost, base+"/admin/bots", token, cookie, nil); status != http.StatusUnprocessableEntity {
		t.Errorf("pasted cookie = %d, want 422", status)
	}
	var a bot.Account
	if status := call(t, http.MethodPost, base+"/admin/bots", token, bot.Input{Label: "Bot mới", Account: "dramadar.moi", SecretRef: "crawler/fb-new"}, &a); status != http.StatusOK || a.Status != bot.StatusPaused {
		t.Fatalf("create = %d %+v", status, a)
	}
	if a.Account != "dramadar.moi" || a.UpdatedAt.IsZero() {
		t.Errorf("created account = %+v, want the account name and an update time", a)
	}

	var list []bot.Account
	call(t, http.MethodGet, base+"/admin/bots", token, nil, &list)
	if len(list) != 4 || list[0].Status != bot.StatusCheckpoint {
		t.Fatalf("list = %+v (checkpoint first)", list)
	}
	checkpoint := list[0]
	var updated bot.Account
	in := bot.Input{Label: checkpoint.Label, Account: checkpoint.Account, SecretRef: checkpoint.SecretRef, Status: bot.StatusActive}
	if status := call(t, http.MethodPut, base+"/admin/bots/"+strconv.FormatInt(checkpoint.ID, 10), token, in, &updated); status != http.StatusOK {
		t.Fatalf("reactivate = %d", status)
	}
	if !updated.UpdatedAt.After(checkpoint.UpdatedAt) || updated.Account != checkpoint.Account {
		t.Errorf("updatedAt %v → %v, account %q → %q", checkpoint.UpdatedAt, updated.UpdatedAt, checkpoint.Account, updated.Account)
	}
	if updated.Status != bot.StatusActive || updated.StatusMessage != nil {
		t.Errorf("reactivated account = %+v, want active with the crawler note cleared", updated)
	}
	in.Status = bot.StatusError
	if status := call(t, http.MethodPut, base+"/admin/bots/"+strconv.FormatInt(checkpoint.ID, 10), token, in, nil); status != http.StatusUnprocessableEntity {
		t.Errorf("editor set error status = %d, want 422", status)
	}
}

func TestAdminSettingsAndAutomation(t *testing.T) {
	base := newAdminServer(t).URL + Prefix
	token := login(t, base)

	var got setting.Response
	call(t, http.MethodGet, base+"/admin/settings", token, nil, &got)
	if !reflect.DeepEqual(got.Settings, setting.Defaults()) || got.UpdatedAt != nil {
		t.Fatalf("initial settings = %+v", got)
	}

	next := setting.Defaults()
	next.HFModel = "not a model id"
	if status := call(t, http.MethodPut, base+"/admin/settings", token, next, nil); status != http.StatusUnprocessableEntity {
		t.Errorf("bad model = %d, want 422", status)
	}
	next.HFModel = "Qwen/Qwen2.5-7B-Instruct"
	next.AutomationEnabled = false
	if status := call(t, http.MethodPut, base+"/admin/settings", token, next, &got); status != http.StatusOK || !reflect.DeepEqual(got.Settings, next) || got.UpdatedAt == nil {
		t.Fatalf("save = %d %+v", status, got)
	}

	var o automation.Overview
	if status := call(t, http.MethodGet, base+"/admin/automation", token, nil, &o); status != http.StatusOK {
		t.Fatalf("automation = %d", status)
	}
	if o.Enabled || o.Model != next.HFModel {
		t.Errorf("automation reflects settings: enabled=%v model=%q", o.Enabled, o.Model)
	}
	if len(o.Workers) != 2 || o.Workers[0].Online || len(o.Runs) != 9 {
		t.Errorf("workers %+v, %d runs", o.Workers, len(o.Runs))
	}
	if crawl := o.Last24h["crawl"]; crawl.Succeeded != 2 || crawl.Failed != 1 || crawl.Items != 23 {
		t.Errorf("crawl stats = %+v", crawl)
	}
}

func TestAdminManualPost(t *testing.T) {
	base := newAdminServer(t).URL + Prefix
	token := login(t, base)

	in := review.NewPost{
		GroupID: "review-da-nang", URL: "https://facebook.com/groups/x/posts/9", PostedAt: time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC),
		Content: "Chủ quán Nguyễn Văn A ở Sơn Trà tính tiền gấp đôi.", Summary: "Khách tố quán ăn tính tiền gấp đôi",
		Location: "Sơn Trà, Đà Nẵng", Categories: []string{"am-thuc"}, Tags: []string{"Ẩm thực"},
	}
	bad := in
	bad.Categories = nil
	if status := call(t, http.MethodPost, base+"/admin/posts", token, bad, nil); status != http.StatusUnprocessableEntity {
		t.Errorf("no category = %d, want 422", status)
	}

	var p review.Post
	if status := call(t, http.MethodPost, base+"/admin/posts", token, in, &p); status != http.StatusOK {
		t.Fatalf("create = %d", status)
	}
	if p.State != review.StateDraft || p.Origin != "manual" || p.Content != in.Content || !slices.Equal(p.Tags, in.Tags) {
		t.Errorf("created post = %+v", p)
	}
	if len(p.History) != 1 || p.History[0].Action != "create" || p.Source.Group != "Review Đà Nẵng" {
		t.Errorf("history %+v, source %+v", p.History, p.Source)
	}
	// Drafts are not public
	if status := call(t, http.MethodGet, base+"/posts/"+p.ID, "", nil, nil); status != http.StatusNotFound {
		t.Errorf("public GET of a manual draft = %d, want 404", status)
	}
}

func TestAdminChannelImport(t *testing.T) {
	srv := newAdminServer(t)
	base := srv.URL + Prefix
	token := login(t, base)
	var bot map[string]any
	if status := call(t, http.MethodPost, base+"/admin/bots", token, map[string]any{"label": "FB Bot", "secretRef": "fb/bot-1"}, &bot); status != http.StatusOK {
		t.Fatalf("create bot = %d", status)
	}

	// One wrong line: nothing is created, every problem is listed by line
	bad := []channel.ImportRow{
		{Line: 2, Name: "Nhóm A", URL: "https://www.facebook.com/groups/a", Bot: "fb bot"},
		{Line: 3, Name: "Nhóm A", URL: "https://www.facebook.com/groups/a2"},
		{Line: 4, Name: "Review Sài Gòn"},
		{Line: 5, Name: "Nhóm C", URL: "facebook.com/groups/c"},
		{Line: 6, Name: "Nhóm D", Bot: "Không có"},
	}
	var res channel.ImportResult
	if status := call(t, http.MethodPost, base+"/admin/channels/import", token, map[string]any{"rows": bad}, &res); status != http.StatusOK || res.Created != 0 {
		t.Fatalf("bad import = %d %+v", status, res)
	}
	lines := []int{}
	for _, e := range res.Errors {
		lines = append(lines, e.Line)
	}
	if !slices.Equal(lines, []int{3, 4, 5, 6}) || !strings.Contains(res.Errors[0].Message, "line 2") || !strings.Contains(res.Errors[3].Message, "Không có") {
		t.Errorf("errors = %+v", res.Errors)
	}
	var channels []channel.Channel
	call(t, http.MethodGet, base+"/admin/channels", token, nil, &channels)
	before := len(channels)

	// All good: every line is created, active, with its bot and the default interval
	good := []channel.ImportRow{
		{Line: 2, Name: "Nhóm A", URL: "https://www.facebook.com/groups/a", Bot: "fb bot", Members: 1200},
		{Line: 3, Name: "Trang B", URL: "https://www.facebook.com/trangb", CrawlIntervalMinutes: 30},
	}
	if status := call(t, http.MethodPost, base+"/admin/channels/import", token, map[string]any{"rows": good}, &res); status != http.StatusOK || res.Created != 2 || len(res.Errors) != 0 {
		t.Fatalf("good import = %d %+v", status, res)
	}
	call(t, http.MethodGet, base+"/admin/channels", token, nil, &channels)
	if len(channels) != before+2 {
		t.Fatalf("channels = %d, want %d", len(channels), before+2)
	}
	for _, c := range channels {
		switch c.Name {
		case "Nhóm A":
			if !c.Active || c.Bot == nil || c.Bot.Label != "FB Bot" || c.CrawlIntervalMinutes != channel.DefaultInterval || c.Members != 1200 {
				t.Errorf("Nhóm A = %+v", c)
			}
		case "Trang B":
			if c.Bot != nil || c.CrawlIntervalMinutes != 30 {
				t.Errorf("Trang B = %+v", c)
			}
		}
	}
	if status := call(t, http.MethodPost, base+"/admin/channels/import", token, map[string]any{"rows": []channel.ImportRow{}}, nil); status != http.StatusUnprocessableEntity {
		t.Errorf("empty import = %d, want 422", status)
	}
}

func TestAdminNewsSourceImport(t *testing.T) {
	srv := newAdminServer(t)
	base := srv.URL + Prefix
	token := login(t, base)
	var sources []newssource.Source
	call(t, http.MethodGet, base+"/admin/news-sources", token, nil, &sources)
	before := len(sources)

	// One wrong line: nothing is created, every problem is listed by line
	bad := []newssource.ImportRow{
		{Line: 2, Name: "Tuổi Trẻ", Domain: "https://tuoitre.vn/thoi-su", Active: true},
		{Line: 3, Name: "Tuổi Trẻ", Domain: "tuoitre2.vn", Active: true},
		{Line: 4, Name: "Tuổi Trẻ Online", Domain: "www.tuoitre.vn", Active: true},
		{Line: 5, Name: "Hỏng", Domain: "không phải tên miền", Active: true},
	}
	var res newssource.ImportResult
	if status := call(t, http.MethodPost, base+"/admin/news-sources/import", token, map[string]any{"rows": bad}, &res); status != http.StatusOK || res.Created != 0 {
		t.Fatalf("bad import = %d %+v", status, res)
	}
	lines := []int{}
	for _, e := range res.Errors {
		lines = append(lines, e.Line)
	}
	if !slices.Equal(lines, []int{3, 4, 5}) || !strings.Contains(res.Errors[1].Message, "tuoitre.vn") {
		t.Errorf("errors = %+v", res.Errors)
	}

	// All good: created with the domain reduced and the switch as given
	good := []newssource.ImportRow{
		{Line: 2, Name: "Tuổi Trẻ", Domain: "https://tuoitre.vn/thoi-su", Active: true},
		{Line: 3, Name: "Thanh Niên", Domain: "thanhnien.vn", Active: false},
	}
	if status := call(t, http.MethodPost, base+"/admin/news-sources/import", token, map[string]any{"rows": good}, &res); status != http.StatusOK || res.Created != 2 || len(res.Errors) != 0 {
		t.Fatalf("good import = %d %+v", status, res)
	}
	call(t, http.MethodGet, base+"/admin/news-sources", token, nil, &sources)
	if len(sources) != before+2 {
		t.Fatalf("sources = %d, want %d", len(sources), before+2)
	}
	for _, s := range sources {
		if s.Name == "Tuổi Trẻ" && (s.Domain != "tuoitre.vn" || !s.Active) || s.Name == "Thanh Niên" && s.Active {
			t.Errorf("source = %+v", s)
		}
	}
}
