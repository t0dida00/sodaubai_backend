package newssource

import "testing"

func TestDomain(t *testing.T) {
	for in, want := range map[string]string{
		"vnexpress.net":                         "vnexpress.net",
		"  https://www.VnExpress.net/thoi-su  ": "vnexpress.net",
		"http://tuoitre.vn:443/?q=1":            "tuoitre.vn",
		"www.thanhnien.vn/":                     "thanhnien.vn",
		"plo.vn.":                               "plo.vn",
		"https://user@dantri.com.vn#top":        "dantri.com.vn",
	} {
		if got := Domain(in); got != want {
			t.Errorf("Domain(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalize(t *testing.T) {
	ok := Input{Name: "  VnExpress ", Domain: "https://vnexpress.net/abc"}
	if err := ok.normalize(); err != nil || ok.Name != "VnExpress" || ok.Domain != "vnexpress.net" {
		t.Errorf("normalize = %v %+v", err, ok)
	}
	for _, in := range []Input{
		{Name: "", Domain: "vnexpress.net"},
		{Name: "Báo", Domain: "localhost"},
		{Name: "Báo", Domain: "vn express.net"},
		{Name: "Báo", Domain: "-bad.vn"},
		{Name: "Báo", Domain: ""},
	} {
		if err := in.normalize(); err == nil {
			t.Errorf("normalize(%+v) accepted", in)
		}
	}
}
