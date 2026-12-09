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
