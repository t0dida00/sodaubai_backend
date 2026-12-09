package bot

import "testing"

func TestInputRefusesCredentials(t *testing.T) {
	ok := Input{Label: " Bot 1 ", SecretRef: "crawler/fb-bot-1", Status: StatusActive}
	if err := ok.normalize(false); err != nil {
		t.Fatalf("valid input refused: %v", err)
	}
	for _, ref := range []string{"c_user=123; xs=abc", "my password", "", "-leading-dash"} {
		in := Input{Label: "Bot", SecretRef: ref, Status: StatusPaused}
		if err := in.normalize(false); err == nil {
			t.Errorf("secretRef %q accepted", ref)
		}
	}
}

func TestAccountIsANameNotACredential(t *testing.T) {
	for _, account := range []string{"", " dramadar.saigon.1 ", "bot@example.com", "https://facebook.com/profile.php?id=1000"} {
		in := Input{Label: "Bot", Account: account, SecretRef: "fb-bot", Status: StatusPaused}
		if err := in.normalize(false); err != nil {
			t.Errorf("account %q refused: %v", account, err)
		}
	}
	for _, account := range []string{"c_user=123; xs=abc", "user mat-khau-123", "a;b"} {
		in := Input{Label: "Bot", Account: account, SecretRef: "fb-bot", Status: StatusPaused}
		if err := in.normalize(false); err == nil {
			t.Errorf("account %q accepted", account)
		}
	}
}

func TestEditorsCannotSetCrawlerStatuses(t *testing.T) {
	in := Input{Label: "Bot", SecretRef: "fb-bot", Status: StatusCheckpoint}
	if err := in.normalize(false); err == nil {
		t.Error("editor set checkpoint")
	}
	create := Input{Label: "Bot", SecretRef: "fb-bot", Status: StatusActive}
	if err := create.normalize(true); err != nil || create.Status != StatusPaused {
		t.Errorf("new account should start paused, got %q (%v)", create.Status, err)
	}
}
