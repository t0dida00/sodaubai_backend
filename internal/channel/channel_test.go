package channel

import "testing"

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"Review Sài Gòn":     "review-sai-gon",
		"  Hội mê Đà Lạt!! ": "hoi-me-da-lat",
		"Khu phố 3 / Quận 7": "khu-pho-3-quan-7",
		"???":                "kenh",
	} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestInputValidation(t *testing.T) {
	ok := Input{Name: " Review ", URL: "https://facebook.com/groups/x", CrawlIntervalMinutes: 60}
	if err := ok.normalize(); err != nil || ok.Name != "Review" {
		t.Fatalf("valid input refused: %v", err)
	}
	noLink := Input{Name: "Không link", URL: "  ", CrawlIntervalMinutes: 60}
	if err := noLink.normalize(); err != nil || noLink.URL != "" {
		t.Fatalf("a channel without a link refused: %v (url %q)", err, noLink.URL)
	}
	for _, bad := range []Input{
		{Name: "", URL: "https://a.b", CrawlIntervalMinutes: 60},
		{Name: "A", URL: "facebook.com/groups/x", CrawlIntervalMinutes: 60},
		{Name: "A", URL: "https://a.b", CrawlIntervalMinutes: 5},
		{Name: "A", URL: "https://a.b", CrawlIntervalMinutes: 60, Members: -1},
	} {
		if err := bad.normalize(); err == nil {
			t.Errorf("invalid input accepted: %+v", bad)
		}
	}
}
