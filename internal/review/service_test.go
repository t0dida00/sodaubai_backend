package review

import (
	"slices"
	"testing"

	"dramadar-backend/internal/post"
)

func TestChangedFields(t *testing.T) {
	before := Post{
		Subject: &post.Subject{Name: "Spa K", Kind: "Spa"}, Location: "Quận 3", Summary: "s", Content: "c",
		Tags: []string{"a", "b"}, Categories: []string{"my-pham", "lua-dao"}, Status: "unverified",
	}
	same := Update{
		Subject: &post.Subject{Name: "Spa K", Kind: "Spa"}, Location: "Quận 3", Summary: "s",
		Tags: []string{"a", "b"}, Categories: []string{"lua-dao", "my-pham"}, Status: "unverified",
	}
	if got := changedFields(before, same); len(got) != 0 {
		t.Errorf("reordered categories reported as changed: %v", got)
	}

	edited := same
	edited.Location = "Quận 1"
	edited.Tags = []string{"b", "a"}
	edited.Categories = []string{"my-pham"}
	edited.Subject = nil
	want := []string{"subject", "location", "tags", "categories"}
	if got := changedFields(before, edited); !slices.Equal(got, want) {
		t.Errorf("changedFields = %v, want %v", got, want)
	}
}

func TestSubjectKindFallsBackToTheFirstName(t *testing.T) {
	valid := func(name, kind string) Update {
		return Update{
			Subject: &post.Subject{Name: name, Kind: kind}, Summary: "Tiêu đề",
			Categories: []string{"lua-dao"}, Status: "unverified",
		}
	}
	// An empty kind becomes the first of the names
	u := valid("MASTER ANH ĐỨC, Nguyễn Anh Đức", "  ")
	if err := normalizeUpdate(&u, post.Categories); err != nil {
		t.Fatalf("empty kind: %v", err)
	}
	if u.Subject.Kind != "MASTER ANH ĐỨC" {
		t.Errorf("kind = %q, want the first name", u.Subject.Kind)
	}
	// A kind the editor typed is kept
	u = valid("Spa K", " Spa ")
	if err := normalizeUpdate(&u, post.Categories); err != nil || u.Subject.Kind != "Spa" {
		t.Errorf("typed kind = %q, %v", u.Subject.Kind, err)
	}
	// A subject with no name at all is still refused
	u = valid("  ", "")
	if err := normalizeUpdate(&u, post.Categories); err == nil {
		t.Error("a subject without a name was accepted")
	}
}

func TestFirstName(t *testing.T) {
	for in, want := range map[string]string{
		"MASTER ANH ĐỨC, Nguyễn Anh Đức": "MASTER ANH ĐỨC",
		" Spa K ":                        "Spa K",
		"A,B,C":                          "A",
		",B":                             "",
	} {
		if got := FirstName(in); got != want {
			t.Errorf("FirstName(%q) = %q, want %q", in, got, want)
		}
	}
}
