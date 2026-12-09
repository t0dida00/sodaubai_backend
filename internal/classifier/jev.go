package classifier

import (
	"context"

	"dramadar-backend/internal/jev"
)

// The yes/no questions asked about a post. One condition each, as the
// Jev docs advise; Relevance combines the answers.
const (
	askDrama = "The post reports, alleges or calls out a specific controversy: an accusation, scam, fraud, " +
		"conflict, dispute, scandal or bad behaviour involving particular people, businesses or organizations."
	askNews = "The post reports a specific recent newsworthy event: an accident, incident, crime, disaster, " +
		"arrest, official decision or other breaking news."
	askVietnam = "The post is about Vietnamese people (living in Vietnam or abroad), or about something that " +
		"happened in Vietnam."
	notVietnam = "People of other nationalities and events in other countries, with no Vietnamese person involved."
	notThat    = "Advertising, promotions, sales, recruitment, greetings, jokes, memes, questions, advice, " +
		"personal stories or general opinions that are not about a specific incident."
)

// Asker puts questions to the model (jev.Client; a fake in tests).
type Asker interface {
	Ask(ctx context.Context, state any, questions map[string]jev.Question) (map[string]jev.Answer, error)
}

// Jev judges posts by asking TypeSafe's Jev model.
type Jev struct{ Client Asker }

// Judge asks whether text is drama, whether it is breaking news, and whether
// it concerns Vietnam.
func (j Jev) Judge(ctx context.Context, text string) (Verdict, error) {
	answers, err := j.Client.Ask(ctx, text, map[string]jev.Question{
		"drama":   jev.Noul(askDrama, notThat),
		"news":    jev.Noul(askNews, notThat),
		"vietnam": jev.Noul(askVietnam, notVietnam),
	})
	if err != nil {
		return Verdict{}, err
	}
	return Verdict{Drama: answers["drama"].Yes(), News: answers["news"].Yes(), Vietnam: answers["vietnam"].Yes()}, nil
}
