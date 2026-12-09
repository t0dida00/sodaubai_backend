// Package hf is a small client of Hugging Face's inference router: chat
// completions (the OpenAI-compatible API) by an open model, used by the
// analysis agents to read a post and answer in JSON.
// Docs: https://huggingface.co/docs/inference-providers
package hf

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// DefaultModel is the model asked when none is configured: it follows the
// JSON format reliably and reads Vietnamese well.
const DefaultModel = "meta-llama/Llama-3.3-70B-Instruct"

const endpoint = "https://router.huggingface.co/v1/chat/completions"

// Client calls the router. The token is only ever sent to URL, as a Bearer token.
type Client struct {
	Token string
	Model string // DefaultModel when empty
	// URL replaces the endpoint in tests.
	URL  string
	HTTP *http.Client // a client with a 90s timeout when nil
}

var defaultHTTP = &http.Client{Timeout: 90 * time.Second}

// Complete sends the instructions (system) and the content (user) and
// returns the model's answer, which it is asked to give as one JSON object.
func (c Client) Complete(ctx context.Context, system, user string) (string, error) {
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
	body, err := json.Marshal(map[string]any{
		"model":           model,
		"temperature":     0,
		"max_tokens":      600,
		"response_format": map[string]string{"type": "json_object"},
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": user},
		},
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")

	res, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("hugging face: %w", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return "", fmt.Errorf("hugging face: %w", err)
	}
	if res.StatusCode != http.StatusOK {
		return "", &StatusError{Status: res.StatusCode, Body: snippet(raw)}
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Choices) == 0 {
		return "", fmt.Errorf("hugging face: unreadable answer: %s", snippet(raw))
	}
	return out.Choices[0].Message.Content, nil
}

// StatusError is an answer from the router other than 200.
type StatusError struct {
	Status int
	Body   string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("hugging face: status %d: %s", e.Status, e.Body)
}

func snippet(b []byte) string {
	const max = 300
	if len(b) > max {
		return string(b[:max]) + "…"
	}
	return string(b)
}
