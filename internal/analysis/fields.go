package analysis

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// Limits on what is taken from the model's answer.
const (
	// MaxTopics is how many topics a post gets at most.
	MaxTopics = 3
	// MaxParticipants is how many names are kept for a post.
	MaxParticipants = 8
	// maxFieldRunes bounds a location or a name; anything longer is not one.
	maxFieldRunes = 80
)

// Topic is one of the site's topics: its id (posts.categories), its label
// (posts.tags; the same labels as the frontend's lib/categories.ts) and what
// the model is told it covers.
type Topic struct {
	ID, Label, About string
}

// Topics in display order; the ids are post.Categories.
var Topics = []Topic{
	{"au-da", "Ẩu đả", "a physical fight, assault or violence between people"},
	{"lua-dao", "Lừa đảo", "a scam, fraud or swindle, or a warning about one"},
	{"tranh-cai", "Tranh cãi", "a public argument, dispute or controversy between people or with a business"},
	{"hoc-duong", "Học đường", "something that happened at a school or university, or among students or teachers"},
	{"cu-dan", "Cư dân", "life in an apartment building or residential area: residents, management boards, neighbours"},
	{"mua-ban-online", "Mua bán online", "buying or selling online: an online shop, marketplace order or livestream sale"},
	{"am-thuc", "Ẩm thực", "food and drink: a restaurant, eatery, café, dish or its price or quality"},
	{"du-lich", "Du lịch", "travel and tourism: a trip, tour, tourist site or tourists"},
	{"luu-tru", "Lưu trú", "accommodation: a hotel, homestay, hostel or rented room"},
	{"su-kien", "Sự kiện", "an organized event: a concert, festival, show, conference or fair"},
	{"my-pham", "Mỹ phẩm", "cosmetics or beauty services: skincare, make-up, a spa or beauty clinic"},
	{"giao-thong", "Giao thông", "traffic or transport: a road accident, driving behaviour, vehicles, roads, traffic police"},
	{"bat-dong-san", "Bất động sản", "real estate: land, houses, apartments for sale or rent, property projects"},
	{"y-te", "Y tế", "health care: a hospital, clinic, doctor, medicine, treatment or disease"},
	{"viec-lam", "Việc làm", "work: an employer, a job, wages, recruitment or a workplace conflict"},
	{"tai-chinh", "Tài chính", "money matters: banking, loans, debt, investment, stocks, gold or insurance"},
	{"cong-nghe", "Công nghệ", "technology: phones, apps, software, the internet or online accounts"},
	{"thu-cung", "Thú cưng", "pets or other animals kept by people"},
	{"tieng-on", "Tiếng ồn", "a noise nuisance: karaoke, loud music, construction noise"},
	{"moi-truong", "Môi trường", "the environment: pollution, rubbish, flooding, the weather or a natural disaster"},
	{"giao-hang", "Giao hàng", "delivery: a shipper, courier or parcel"},
	{"thoi-trang", "Thời trang", "fashion: clothes, shoes, accessories or a clothing shop"},
	{"showbiz", "Showbiz", "celebrities and entertainment: singers, actors, influencers, films, music"},
	{"the-thao", "Thể thao", "sports: a match, athlete, team or sporting event"},
	{"gia-dinh", "Gia đình", "family matters: marriage, in-laws, parents and children, inheritance"},
}

// fieldsPrompt instructs the three field agents (Tag, Location,
// Participants) in one request; each has its own rules and its own key in
// the answer.
var fieldsPrompt = func() string {
	var b strings.Builder
	b.WriteString(`You analyze one Vietnamese social media post for a site that tracks controversies and breaking news.
Reply with one JSON object and nothing else, with exactly these keys:
{"topics": [], "location": "", "participants": []}

Use only what the post itself says. Never guess and never add knowledge of your own.
When the post gives no information for a field, leave it empty ([] or "").

"topics": the ids (at most 3, most fitting first) of the topics below that are a main subject of the post.
A topic only mentioned in passing does not count. [] when none fits.
`)
	for _, t := range Topics {
		fmt.Fprintf(&b, "- %s: %s\n", t.ID, t.About)
	}
	b.WriteString(`
"location": where what the post reports happened, as a short Vietnamese place name taken from the post, from the
smallest unit it names up to the province or city (for example "Quận 3, TP.HCM", "Phú Thọ", "phố Nguyễn Văn Tuyết, Hà Nội").
"" when the post does not say where, or is not about one place.

"participants": the names, exactly as written in the post, of the specific people, businesses, shops, brands or
organizations directly involved in what the post reports. Leave out places, media outlets, the page that posted it,
and descriptions that are not names ("khách hàng", "chủ quán", "một tài xế"). [] when the post names nobody.`)
	return b.String()
}()

// Fields is what the field agents found in a post; an empty field means the
// post gave no information for it.
type Fields struct {
	Topics       []Topic
	Location     string
	Participants []string
}

// parseFields reads the model's answer about text. It keeps only what can be
// trusted: known topic ids, a location of sane length, and names that really
// occur in the post (a name the model made up is dropped). An answer that is
// not the expected JSON is an error.
func parseFields(answer, text string) (Fields, error) {
	var raw struct {
		Topics       json.RawMessage `json:"topics"`
		Location     json.RawMessage `json:"location"`
		Participants json.RawMessage `json:"participants"`
	}
	if err := json.Unmarshal([]byte(jsonObject(answer)), &raw); err != nil {
		return Fields{}, fmt.Errorf("analysis: unreadable answer: %w", err)
	}
	f := Fields{Topics: []Topic{}, Participants: []string{}}
	for _, id := range texts(raw.Topics) {
		i := slices.IndexFunc(Topics, func(t Topic) bool { return t.ID == strings.TrimSpace(id) })
		if i >= 0 && len(f.Topics) < MaxTopics && !slices.ContainsFunc(f.Topics, func(t Topic) bool { return t.ID == Topics[i].ID }) {
			f.Topics = append(f.Topics, Topics[i])
		}
	}
	if loc := strings.TrimSpace(strings.Join(texts(raw.Location), ", ")); utf8.RuneCountInString(loc) <= maxFieldRunes {
		f.Location = loc
	}
	lower := strings.ToLower(text)
	for _, name := range texts(raw.Participants) {
		name = strings.TrimSpace(name)
		if name == "" || utf8.RuneCountInString(name) > maxFieldRunes || len(f.Participants) >= MaxParticipants {
			continue
		}
		if !strings.Contains(lower, strings.ToLower(name)) {
			continue
		}
		if !slices.ContainsFunc(f.Participants, func(p string) bool { return strings.EqualFold(p, name) }) {
			f.Participants = append(f.Participants, name)
		}
	}
	return f, nil
}

// texts reads a value the model wrote as a string or as a list of strings
// (it sometimes answers one for the other); anything else is nothing.
func texts(raw json.RawMessage) []string {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		if strings.TrimSpace(one) == "" {
			return nil
		}
		return []string{one}
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		return many
	}
	return nil
}

// jsonObject returns the JSON object inside answer: models sometimes wrap it
// in a code fence or a sentence.
func jsonObject(answer string) string {
	start, end := strings.Index(answer, "{"), strings.LastIndex(answer, "}")
	if start < 0 || end < start {
		return answer
	}
	return answer[start : end+1]
}

// repostPrompt instructs the duplicate agent about two look-alike posts.
const repostPrompt = `You compare two Vietnamese social media posts, A and B, given as JSON.
Reply with one JSON object and nothing else: {"repost": true} or {"repost": false}.

true: B repeats A. It is the same text, or the same story told with essentially the same content
(copied, shared or lightly reworded).
false: B is only about the same topic, the same person or the same place; or it is a follow-up that brings
new information. When in doubt, answer false.`

// parseRepost reads the duplicate agent's answer; anything but a clear
// "true" is not a repost.
func parseRepost(answer string) (bool, error) {
	var raw struct {
		Repost *bool `json:"repost"`
	}
	if err := json.Unmarshal([]byte(jsonObject(answer)), &raw); err != nil || raw.Repost == nil {
		return false, fmt.Errorf("analysis: unreadable answer about a repost: %.200s", answer)
	}
	return *raw.Repost, nil
}
