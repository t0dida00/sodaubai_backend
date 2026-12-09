package setting

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"dramadar-backend/internal/auth"
	"dramadar-backend/internal/db/dbtest"
)

func TestTelegramSettings(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()
	var editor auth.Editor
	if err := pool.QueryRow(ctx, `INSERT INTO editors (email, name, password_hash) VALUES ('e@example.com', 'E', 'x') RETURNING id`).Scan(&editor.ID); err != nil {
		t.Fatal(err)
	}
	svc := NewService(pool)
	token := "123456789:AAH" + strings.Repeat("x", 32)

	if err := svc.SetTelegramToken(ctx, editor, "my-password"); err == nil {
		t.Error("a token of the wrong shape was saved")
	}
	if err := svc.SetTelegramToken(ctx, editor, " "+token+" "); err != nil {
		t.Fatal(err)
	}
	res, err := svc.Get(ctx)
	if err != nil || !res.TelegramTokenSet || !res.TelegramEnabled {
		t.Fatalf("Get = %+v, %v", res, err)
	}
	// The token is never in the response
	b, _ := json.Marshal(res)
	if strings.Contains(string(b), "AAH") {
		t.Errorf("response leaks the token: %s", b)
	}
	if got, _ := svc.TelegramToken(ctx); got != token {
		t.Errorf("stored token = %q", got)
	}

	// Chat id and site address are ordinary settings, checked
	next := res.Settings
	next.TelegramChatID = "nhóm của tôi"
	if _, err := svc.Update(ctx, editor, next); err == nil {
		t.Error("a bad chat id was saved")
	}
	next.TelegramChatID, next.SiteURL = "-1001234567890", "https://dramadar.example/admin"
	if _, err := svc.Update(ctx, editor, next); err == nil {
		t.Error("a site address with a path was saved")
	}
	next.SiteURL = "https://dramadar.example"
	if res, err = svc.Update(ctx, editor, next); err != nil || res.TelegramChatID != "-1001234567890" || !res.TelegramTokenSet {
		t.Errorf("Update = %+v, %v", res, err)
	}

	// Removing the token
	if err := svc.SetTelegramToken(ctx, editor, ""); err != nil {
		t.Fatal(err)
	}
	if res, _ := svc.Get(ctx); res.TelegramTokenSet {
		t.Error("token still set after removing it")
	}
}
