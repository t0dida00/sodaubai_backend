package review

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"
)

// ValidationError explains, in Vietnamese for the editor, why input was refused.
type ValidationError struct {
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

func invalid(format string, args ...any) error {
	return &ValidationError{Message: fmt.Sprintf(format, args...)}
}

// Limits on editable fields.
const (
	maxSummary  = 300
	maxContent  = 20000
	maxLocation = 200
	maxSubject  = 120
	maxTags     = 10
	maxTag      = 40
	maxLinks    = 20
	maxLinkText = 300
)

// normalizeUpdate trims and validates u in place.
// normalizeUpdate checks an edit. allowed is every topic value a post may
// carry: the built-in ones and the ones editors have added (internal/topic).
func normalizeUpdate(u *Update, allowed []string) error {
	u.Location = strings.TrimSpace(u.Location)
	u.Summary = strings.TrimSpace(u.Summary)

	if u.Summary == "" {
		return invalid("The title cannot be empty")
	}
	if utf8.RuneCountInString(u.Summary) > maxSummary {
		return invalid("The title can have at most %d characters", maxSummary)
	}
	if utf8.RuneCountInString(u.Location) > maxLocation {
		return invalid("The location can have at most %d characters", maxLocation)
	}

	if u.Subject != nil {
		u.Subject.Name = strings.TrimSpace(u.Subject.Name)
		// The kind is optional in the form: left empty, it becomes the first of
		// the names ("MASTER ANH ĐỨC, Nguyễn Anh Đức" → "MASTER ANH ĐỨC"), which
		// is also what the home page's "Đang hot" shows.
		if u.Subject.Kind = strings.TrimSpace(u.Subject.Kind); u.Subject.Kind == "" {
			u.Subject.Kind = FirstName(u.Subject.Name)
		}
		if u.Subject.Name == "" || u.Subject.Kind == "" {
			return invalid("A subject needs a name")
		}
		if utf8.RuneCountInString(u.Subject.Name) > maxSubject || utf8.RuneCountInString(u.Subject.Kind) > maxSubject {
			return invalid("The subject's name and kind can have at most %d characters", maxSubject)
		}
	}

	tags, err := normalizeTags(u.Tags)
	if err != nil {
		return err
	}
	u.Tags = tags

	if len(u.Categories) == 0 {
		return invalid("Choose at least one topic")
	}
	var categories []string
	for _, c := range u.Categories {
		if !slices.Contains(allowed, c) {
			return invalid("Unknown topic: %s", c)
		}
		if !slices.Contains(categories, c) {
			categories = append(categories, c)
		}
	}
	u.Categories = categories

	if u.Status != "verified" && u.Status != "unverified" && u.Status != "responded" {
		return invalid("Invalid verification status")
	}
	return nil
}

func normalizeTags(in []string) ([]string, error) {
	tags := []string{}
	for _, t := range in {
		t = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(t), "#"))
		if t == "" || slices.Contains(tags, t) {
			continue
		}
		if utf8.RuneCountInString(t) > maxTag {
			return nil, invalid("Each tag can have at most %d characters", maxTag)
		}
		tags = append(tags, t)
	}
	if len(tags) > maxTags {
		return nil, invalid("At most %d tags", maxTags)
	}
	return tags, nil
}

// normalizeLinks trims and validates news links in place.
func normalizeLinks(links []LinkInput) error {
	if len(links) > maxLinks {
		return invalid("At most %d news links", maxLinks)
	}
	for i := range links {
		l := &links[i]
		l.Title = strings.TrimSpace(l.Title)
		l.Publisher = strings.TrimSpace(l.Publisher)
		l.URL = strings.TrimSpace(l.URL)
		n := i + 1
		if l.Title == "" || l.Publisher == "" {
			return invalid("Link %d needs a title and a publisher", n)
		}
		if utf8.RuneCountInString(l.Title) > maxLinkText || utf8.RuneCountInString(l.Publisher) > maxLinkText {
			return invalid("Link %d: the title and publisher can have at most %d characters", n, maxLinkText)
		}
		u, err := url.Parse(l.URL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return invalid("Link %d: the address must start with http:// or https://", n)
		}
		if l.PublishedAt.IsZero() {
			return invalid("Link %d needs a publication date", n)
		}
	}
	return nil
}

// FirstName is the first of a subject's names ("A, B" → "A"), used as the
// kind when an editor leaves that field empty.
func FirstName(name string) string {
	first, _, _ := strings.Cut(name, ",")
	return strings.TrimSpace(first)
}
