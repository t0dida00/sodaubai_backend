package topic

import (
	"context"
	"testing"

	"dramadar-backend/internal/db/dbtest"
	"dramadar-backend/internal/post"
)

func TestSlugWritesAValueLikeTheBuiltInOnes(t *testing.T) {
	for label, want := range map[string]string{
		"Hàng giả":          "hang-gia",
		"Lừa đảo":           "lua-dao", // the same value the built-in topic has
		"Ẩu đả":             "au-da",
		"  Thú   cưng  ":    "thu-cung",
		"Mua bán online":    "mua-ban-online",
		"Shop 24/7":         "shop-24-7",
		"Đặt-cọc":           "dat-coc",
		"!!!":               "",
		"Bất động sản (HN)": "bat-dong-san-hn",
	} {
		if got := Slug(label); got != want {
			t.Errorf("Slug(%q) = %q, want %q", label, got, want)
		}
	}
}

// Every built-in value is what Slug writes for its own name, so a topic typed
// by hand lands on the built-in one instead of making a second topic.
func TestBuiltInValuesAreTheirOwnSlug(t *testing.T) {
	for _, c := range post.Categories {
		if got := Slug(c); got != c {
			t.Errorf("Slug(%q) = %q: the built-in values must survive Slug unchanged", c, got)
		}
	}
}

func TestAddStoresATopicAndNeverTheSameNameTwice(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()
	svc := NewService(pool)

	first, err := svc.Add(ctx, "Hàng giả", "Biên tập viên A")
	if err != nil {
		t.Fatal(err)
	}
	if first.Value != "hang-gia" || first.Label != "Hàng giả" {
		t.Errorf("added = %+v, want the name with a value derived from it", first)
	}

	// The same name written differently gives the topic back, not a second one.
	for _, again := range []string{"Hàng giả", "  hàng giả  ", "HÀNG GIẢ"} {
		got, err := svc.Add(ctx, again, "Biên tập viên B")
		if err != nil {
			t.Fatalf("adding %q again: %v", again, err)
		}
		if got.Value != first.Value {
			t.Errorf("%q = %q, want the topic already stored (%q)", again, got.Value, first.Value)
		}
	}
	list, err := svc.Custom(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Errorf("topics = %+v, want the one topic", list)
	}

	// A name one of the built-in topics already holds gives that one back.
	built, err := svc.Add(ctx, "Lừa đảo", "Biên tập viên A")
	if err != nil {
		t.Fatal(err)
	}
	if built.Value != "lua-dao" {
		t.Errorf("built-in name = %q, want lua-dao", built.Value)
	}
	if list, _ := svc.Custom(ctx); len(list) != 1 {
		t.Errorf("topics = %+v: a built-in name must not be stored again", list)
	}
}

func TestAddRefusesANameItCannotUse(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()
	svc := NewService(pool)

	for _, label := range []string{"", "   ", "!!!", "---"} {
		if _, err := svc.Add(ctx, label, "A"); err == nil {
			t.Errorf("%q was accepted, want a message asking for a usable name", label)
		}
	}
	long := ""
	for range MaxLabelRunes + 1 {
		long += "a"
	}
	if _, err := svc.Add(ctx, long, "A"); err == nil {
		t.Error("a name over the limit was accepted")
	}
}

// Values lists the built-in topics and the added ones together.
func TestValuesHoldsBothKinds(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()
	svc := NewService(pool)
	if _, err := svc.Add(ctx, "Hàng giả", "A"); err != nil {
		t.Fatal(err)
	}

	values, err := svc.Values(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(values) != len(post.Categories)+1 {
		t.Fatalf("values = %d, want the %d built-in ones and the added one", len(values), len(post.Categories))
	}
	if values[0] != post.Categories[0] {
		t.Errorf("values start with %q, want the built-in ones first in their display order", values[0])
	}
	if values[len(values)-1] != "hang-gia" {
		t.Errorf("values end with %q, want the added topic", values[len(values)-1])
	}
}
