package csvx

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSafe(t *testing.T) {
	for in, want := range map[string]string{
		"":                    "",
		"Nhóm A":              "Nhóm A",
		"=HYPERLINK(\"x\")":   "'=HYPERLINK(\"x\")",
		"+1+1":                "'+1+1",
		"@SUM(A1)":            "'@SUM(A1)",
		"-2+3":                "'-2+3",
		"-5":                  "-5",
		"-1.5":                "-1.5",
		"\t=cmd":              "'\t=cmd",
		"a=b":                 "a=b",
		"https://example.com": "https://example.com",
	} {
		if got := Safe(in); got != want {
			t.Errorf("Safe(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFileName(t *testing.T) {
	at := time.Date(2026, 12, 9, 17, 5, 0, 0, time.FixedZone("ICT", 7*3600))
	if got := FileName("BotAccounts", at); got != "BotAccounts_Export_09-12-2026-17-05.csv" {
		t.Errorf("FileName = %q", got)
	}
}

func TestWrite(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	Write(rec, req, slog.New(slog.NewTextHandler(io.Discard, nil)), "log-2026-12-09.csv",
		[]string{"name", "note"}, [][]string{{"Lưu Thị Nhi", "say \"hi\", ok"}, {"=1+1", "line\nbreak"}})
	if ct := rec.Header().Get("Content-Type"); ct != "text/csv; charset=utf-8" {
		t.Errorf("content type %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); cd != `attachment; filename=log-2026-12-09.csv` {
		t.Errorf("disposition %q", cd)
	}
	want := "\xef\xbb\xbfname,note\r\nLưu Thị Nhi,\"say \"\"hi\"\", ok\"\r\n'=1+1,\"line\r\nbreak\"\r\n"
	if got := rec.Body.String(); got != want {
		t.Errorf("body\n%q\nwant\n%q", got, want)
	}
	if !strings.HasPrefix(rec.Body.String(), bom) {
		t.Error("no byte order mark")
	}
}
