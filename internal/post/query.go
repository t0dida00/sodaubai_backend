package post

import (
	"net/url"
	"strconv"
	"strings"
)

// PageSize is the number of posts per results page (PAGE_SIZE in the UI).
const PageSize = 10

// MaxQueryRunes bounds a search: longer keywords are cut, so a request cannot
// make the search do unbounded work.
const MaxQueryRunes = 200

// Categories are the topic values a post can belong to, in display order
// (dramarada src/lib/categories.ts — keep in sync).
var Categories = []string{
	"au-da", "lua-dao", "tranh-cai", "hoc-duong", "cu-dan", "mua-ban-online",
	"am-thuc", "du-lich", "luu-tru", "su-kien", "my-pham", "giao-thong",
	"bat-dong-san", "y-te", "viec-lam", "tai-chinh", "cong-nghe", "thu-cung",
	"tieng-on", "moi-truong", "giao-hang", "thoi-trang", "showbiz", "the-thao",
	"gia-dinh",
}

// MaxCategoryRunes bounds a topic value, so a long string cannot be sent as one.
const MaxCategoryRunes = 60

// isTopicValue reports whether c is shaped like a topic value: lowercase
// letters, digits and "-", as topic.Slug writes them.
func isTopicValue(c string) bool {
	if c == "" || len(c) > MaxCategoryRunes {
		return false
	}
	for _, r := range c {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

// Time ranges and sort orders accepted by the list endpoint.
const (
	RangeToday = "today"
	Range7d    = "7d"
	Range30d   = "30d"
	RangeAll   = "all"

	SortNewest = "newest"
	SortOldest = "oldest"

	CategoryAll = "all"
)

// Query holds the filters of the list endpoint.
type Query struct {
	Q        string `json:"q"`
	Category string `json:"category"`
	Range    string `json:"range"`
	Sort     string `json:"sort"`
	// Page starts at 1.
	Page int `json:"page"`
}

// DefaultQuery is used for missing or invalid parameters.
var DefaultQuery = Query{Category: CategoryAll, Range: Range7d, Sort: SortNewest, Page: 1}

// ParseQuery reads the filters from URL parameters. Like the UI
// (fromSearchParams), invalid values fall back to the defaults instead of
// failing the request.
func ParseQuery(v url.Values) Query {
	q := DefaultQuery
	q.Q = strings.TrimSpace(v.Get("q"))
	if r := []rune(q.Q); len(r) > MaxQueryRunes {
		q.Q = strings.TrimSpace(string(r[:MaxQueryRunes]))
	}
	/*
	 * Any value shaped like a topic is taken, not only the built-in ones: editors can add topics of their own
	 * (internal/topic), and this parser has no database to ask. A value naming no topic simply matches no post,
	 * which is what an unknown category did before as well.
	 */
	if c := v.Get("category"); c == CategoryAll || isTopicValue(c) {
		q.Category = c
	}
	if r := v.Get("range"); r == RangeToday || r == Range7d || r == Range30d || r == RangeAll {
		q.Range = r
	}
	if s := v.Get("sort"); s == SortNewest || s == SortOldest {
		q.Sort = s
	}
	if p, err := strconv.Atoi(strings.TrimSpace(v.Get("page"))); err == nil && p > 0 {
		q.Page = p
	}
	return q
}

// ListResponse is the body of the list endpoint.
type ListResponse struct {
	// Items are the posts on the current page.
	Items []Post `json:"items"`
	// Total is the number of posts in the time range (before category/keywords).
	Total int `json:"total"`
	// Matched is the number of posts matching all filters, across all pages.
	Matched int `json:"matched"`
	// Page is the page actually returned (clamped to [1, page count]).
	Page     int `json:"page"`
	PageSize int `json:"pageSize"`
}
