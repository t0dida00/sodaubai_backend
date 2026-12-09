package api

import (
	"encoding/csv"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"dramadar-backend/internal/bot"
	"dramadar-backend/internal/monitor"
)

// crawlFile is the crawl log's file name: <Section>_Export_dd-mm-yyyy-HH-mm.csv.
var crawlFile = regexp.MustCompile(`filename=CrawlLog_Export_\d{2}-\d{2}-\d{4}-\d{2}-\d{2}\.csv$`)

// download GETs a CSV export and returns its rows (header first).
func download(t *testing.T, url, token string) (int, string, [][]string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		return res.StatusCode, "", nil
	}
	text, ok := strings.CutPrefix(string(body), "\xef\xbb\xbf")
	if !ok {
		t.Errorf("%s: no byte order mark", url)
	}
	rows, err := csv.NewReader(strings.NewReader(text)).ReadAll()
	if err != nil {
		t.Fatalf("%s: %v", url, err)
	}
	return res.StatusCode, res.Header.Get("Content-Disposition"), rows
}

func TestAdminMonitorExport(t *testing.T) {
	srv := newAdminServer(t)
	base := srv.URL + Prefix
	if status, _, _ := download(t, base+"/admin/monitor/crawls/export", ""); status != http.StatusUnauthorized {
		t.Errorf("export without a session = %d, want 401", status)
	}
	token := login(t, base)

	status, disposition, rows := download(t, base+"/admin/monitor/crawls/export?status=failed", token)
	if status != http.StatusOK || !crawlFile.MatchString(disposition) {
		t.Fatalf("crawl export = %d %q", status, disposition)
	}
	if !slices.Equal(rows[0], monitor.CrawlColumns) {
		t.Errorf("crawl header = %q", rows[0])
	}
	for _, r := range rows[1:] {
		if r[2] != "failed" {
			t.Errorf("status filter not applied: %q", r)
		}
	}

	status, disposition, rows = download(t, base+"/admin/monitor/activity/export?category=posts", token)
	if status != http.StatusOK || !regexp.MustCompile(`filename=PostLog_Export_\d{2}-\d{2}-\d{4}-\d{2}-\d{2}\.csv$`).MatchString(disposition) {
		t.Fatalf("activity export = %d %q", status, disposition)
	}
	if !slices.Equal(rows[0], monitor.ActivityColumns) {
		t.Errorf("activity header = %q", rows[0])
	}
	for _, r := range rows[1:] {
		if r[1] != "posts" {
			t.Errorf("category filter not applied: %q", r)
		}
	}
	if status, _, _ := download(t, base+"/admin/monitor/activity/export?from=2026-12-09&to=2026-12-01", token); status != http.StatusUnprocessableEntity {
		t.Errorf("reversed range = %d, want 422", status)
	}
}

func TestAdminBotsCSV(t *testing.T) {
	srv := newAdminServer(t)
	base := srv.URL + Prefix
	token := login(t, base)
	if status := call(t, http.MethodPost, base+"/admin/bots", token, map[string]any{"label": "FB Bot", "secretRef": "fb/bot-1"}, nil); status != http.StatusOK {
		t.Fatalf("create bot = %d", status)
	}

	// One wrong line: nothing is created, every problem is listed by line
	bad := []bot.ImportRow{
		{Line: 2, Label: "Bot Sài Gòn", Account: "saigon.bot", SecretRef: "fb/saigon"},
		{Line: 3, Label: "bot sài gòn", SecretRef: "fb/saigon-2"},
		{Line: 4, Label: "fb bot", SecretRef: "fb/other"},
		{Line: 5, Label: "Bot cookie", SecretRef: "c_user=1; xs=abc"},
		{Line: 6, Label: "Bot pass", Account: "user matkhau123", SecretRef: "fb/pass"},
	}
	var res bot.ImportResult
	if status := call(t, http.MethodPost, base+"/admin/bots/import", token, map[string]any{"rows": bad}, &res); status != http.StatusOK || res.Created != 0 {
		t.Fatalf("bad import = %d %+v", status, res)
	}
	lines := []int{}
	for _, e := range res.Errors {
		lines = append(lines, e.Line)
	}
	if !slices.Equal(lines, []int{3, 4, 5, 6}) || !strings.Contains(res.Errors[0].Message, "line 2") {
		t.Errorf("errors = %+v", res.Errors)
	}

	good := []bot.ImportRow{
		{Line: 2, Label: "Bot Sài Gòn", Account: "saigon.bot", SecretRef: "fb/saigon"},
		{Line: 3, Label: "=Bot Hà Nội", SecretRef: "fb/hanoi"},
	}
	if status := call(t, http.MethodPost, base+"/admin/bots/import", token, map[string]any{"rows": good}, &res); status != http.StatusOK || res.Created != 2 || len(res.Errors) != 0 {
		t.Fatalf("good import = %d %+v", status, res)
	}
	var list []bot.Account
	call(t, http.MethodGet, base+"/admin/bots", token, nil, &list)
	for _, a := range list {
		if a.Label == "Bot Sài Gòn" && (a.Status != bot.StatusPaused || a.Account != "saigon.bot") {
			t.Errorf("imported account = %+v, want paused with its account", a)
		}
	}
	if status := call(t, http.MethodPost, base+"/admin/bots/import", token, map[string]any{"rows": []bot.ImportRow{}}, nil); status != http.StatusUnprocessableEntity {
		t.Errorf("empty import = %d, want 422", status)
	}

	status, disposition, rows := download(t, base+"/admin/bots/export", token)
	if status != http.StatusOK || !regexp.MustCompile(`filename=BotAccounts_Export_\d{2}-\d{2}-\d{4}-\d{2}-\d{2}\.csv$`).MatchString(disposition) {
		t.Fatalf("export = %d %q", status, disposition)
	}
	if !slices.Equal(rows[0], bot.ExportColumns) || len(rows) != len(list)+1 {
		t.Fatalf("export has %d rows for %d accounts, header %q", len(rows)-1, len(list), rows[0])
	}
	labels := []string{}
	for _, r := range rows[1:] {
		labels = append(labels, r[1])
	}
	// A label a spreadsheet would run as a formula is made inert
	if !slices.Contains(labels, "'=Bot Hà Nội") || !slices.Contains(labels, "Bot Sài Gòn") {
		t.Errorf("exported labels = %q", labels)
	}
}
