// Package jev is a small client of Jev, TypeSafe's decision model. Jev does
// not write text: it answers questions about a given content ("state") with
// probabilities: yes/no questions (Noul) and pick-one questions (Choice).
// Docs: https://docs.typesafe.ai/api/system-one
package jev

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// DefaultModel is the model asked when none is configured.
const DefaultModel = "jev-latest"

const endpoint = "https://api.typesafe.ai/v1/systemone"

// Question is one question about the state.
type Question struct {
	Type         string            `json:"type"`
	Instructions string            `json:"instructions"`
	Criteria     map[string]string `json:"criteria,omitempty"`
}

// Noul is a yes/no question, phrased so that a high probability means yes.
// whenFalse, if not empty, describes what is NOT a yes.
func Noul(instructions, whenFalse string) Question {
	q := Question{Type: "noul", Instructions: instructions}
	if whenFalse != "" {
		q.Criteria = map[string]string{"false": whenFalse}
	}
	return q
}

// Choice asks to pick one of the options (name → description).
func Choice(instructions string, options map[string]string) Question {
	return Question{Type: "choice", Instructions: instructions, Criteria: options}
}

// Answer is Jev's answer to one question.
type Answer struct {
	Type string `json:"type"`
	// Noul is the probability of yes (Noul questions).
	Noul *float64 `json:"noul"`
	// Choice is the most likely option and Probabilities every option's
	// probability (Choice questions).
	Choice        string             `json:"choice"`
	Probabilities map[string]float64 `json:"probabilities"`
}

// Yes is the probability of yes of a Noul answer (0 for another kind).
func (a Answer) Yes() float64 {
	if a.Noul == nil {
		return 0
	}
	return *a.Noul
}

// Client calls Jev. The key is only ever sent to URL, as a Bearer token.
type Client struct {
	Key   string
	Model string // DefaultModel when empty
	// URL replaces the endpoint in tests.
	URL  string
	HTTP *http.Client // a client with a 60s timeout when nil
}

var defaultHTTP = &http.Client{Timeout: 60 * time.Second}

// Ask puts the questions about state (a text or any JSON value) and returns
// the answers under the questions' names. Every question is answered on its
// own, against the same state.
func (c Client) Ask(ctx context.Context, state any, questions map[string]Question) (map[string]Answer, error) {
	model, url, client := c.Model, c.URL, c.HTTP
	if model == "" {
		model = DefaultModel
	}
	if url == "" {
		url = endpoint
	}
	if client == nil {
		client = defaultHTTP
	}
	body, err := json.Marshal(map[string]any{"model": model, "state": state, "questions": questions})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	req.Header.Set("Content-Type", "application/json")

	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("jev: %w", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("jev: %w", err)
	}
	if res.StatusCode != http.StatusOK {
		return nil, &StatusError{Status: res.StatusCode, Body: snippet(raw)}
	}
	var out struct {
		Answers map[string]Answer `json:"answers"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("jev: unreadable answer: %w", err)
	}
	for name, q := range questions {
		a, ok := out.Answers[name]
		if !ok || (q.Type == "noul" && a.Noul == nil) || (q.Type == "choice" && a.Choice == "") {
			return nil, fmt.Errorf("jev: no answer to %q: %s", name, snippet(raw))
		}
	}
	return out.Answers, nil
}

// StatusError is an answer from Jev other than 200.
type StatusError struct {
	Status int
	Body   string
}

func (e *StatusError) Error() string { return fmt.Sprintf("jev: status %d: %s", e.Status, e.Body) }

func snippet(b []byte) string {
	const max = 300
	if len(b) > max {
		return string(b[:max]) + "…"
	}
	return string(b)
}
