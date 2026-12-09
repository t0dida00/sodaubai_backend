package jev

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAsk(t *testing.T) {
	var got struct {
		auth string
		body struct {
			Model     string              `json:"model"`
			State     string              `json:"state"`
			Questions map[string]Question `json:"questions"`
		}
	}
	answer := `{"model":"jev-1.14.0","answers":{
		"drama":{"type":"noul","noul":0.91},
		"where":{"type":"choice","choice":"Hà Nội","confidence":0.8,"probabilities":{"Hà Nội":0.85,"none":0.15}}},
		"usage":{"input_tokens":120,"output_tokens":12}}`
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.auth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &got.body)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	defer srv.Close()
	client := Client{Key: "test-key", URL: srv.URL}
	questions := map[string]Question{
		"drama": Noul("The post is drama", "An advert"),
		"where": Choice("Where?", map[string]string{"Hà Nội": "", "none": "Not said"}),
	}

	answers, err := client.Ask(context.Background(), "Khách tố quán ăn ở Hà Nội", questions)
	if err != nil {
		t.Fatal(err)
	}
	if answers["drama"].Yes() != 0.91 || answers["where"].Choice != "Hà Nội" || answers["where"].Probabilities["Hà Nội"] != 0.85 {
		t.Errorf("answers = %+v", answers)
	}
	if got.auth != "Bearer test-key" {
		t.Errorf("Authorization = %q", got.auth)
	}
	if got.body.Model != DefaultModel || got.body.State != "Khách tố quán ăn ở Hà Nội" || len(got.body.Questions) != 2 {
		t.Errorf("request = %+v", got.body)
	}
	if q := got.body.Questions["drama"]; q.Type != "noul" || q.Criteria["false"] != "An advert" {
		t.Errorf("noul question = %+v", q)
	}
	if q := got.body.Questions["where"]; q.Type != "choice" || len(q.Criteria) != 2 {
		t.Errorf("choice question = %+v", q)
	}

	// A refused request is an error with the status.
	status, answer = http.StatusUnauthorized, `{"detail":"invalid key"}`
	var statusErr *StatusError
	if _, err := client.Ask(context.Background(), "x", questions); !errors.As(err, &statusErr) || statusErr.Status != 401 {
		t.Errorf("401 → %v", err)
	}
	// So is an answer that leaves a question out.
	status, answer = http.StatusOK, `{"answers":{"drama":{"type":"noul","noul":0.9}}}`
	if _, err := client.Ask(context.Background(), "x", questions); err == nil {
		t.Error("an incomplete answer was accepted")
	}
}
