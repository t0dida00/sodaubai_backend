package hf

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestComplete(t *testing.T) {
	var got struct {
		auth string
		body struct {
			Model          string            `json:"model"`
			ResponseFormat map[string]string `json:"response_format"`
			Messages       []struct{ Role, Content string }
		}
	}
	status, answer := http.StatusOK, `{"choices":[{"message":{"role":"assistant","content":"{\"ok\":true}"}}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.auth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &got.body)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	defer srv.Close()
	client := Client{Token: "test-token", URL: srv.URL}

	text, err := client.Complete(context.Background(), "Reply in JSON", "Khách tố quán ăn")
	if err != nil || text != `{"ok":true}` {
		t.Fatalf("answer = %q, %v", text, err)
	}
	if got.auth != "Bearer test-token" || got.body.Model != DefaultModel || got.body.ResponseFormat["type"] != "json_object" {
		t.Errorf("request: auth %q, body %+v", got.auth, got.body)
	}
	if m := got.body.Messages; len(m) != 2 || m[0].Role != "system" || m[0].Content != "Reply in JSON" || m[1].Role != "user" || m[1].Content != "Khách tố quán ăn" {
		t.Errorf("messages = %+v", got.body.Messages)
	}

	status, answer = http.StatusTooManyRequests, `{"error":"rate limited"}`
	var statusErr *StatusError
	if _, err := client.Complete(context.Background(), "s", "u"); !errors.As(err, &statusErr) || statusErr.Status != 429 {
		t.Errorf("429 → %v", err)
	}
	status, answer = http.StatusOK, `{"choices":[]}`
	if _, err := client.Complete(context.Background(), "s", "u"); err == nil {
		t.Error("an answer without a choice was accepted")
	}
}
