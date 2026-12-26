package config

import (
	"os"
	"path/filepath"
	"testing"
)

func checkErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	checkErr(t, os.WriteFile(path, []byte(`# config
TELEGRAM_BOT_TOKEN="123:dummy"
TELEGRAM_CHAT_ID=42
GITHUB_POLL_INTERVAL=60
GITHUB_TOKEN_TEST_ORG=example
DATABASE_PATH=data/state.db
`), 0600))
	t.Setenv("TELEGRAM_BOT_TOKEN", "123:override")
	t.Setenv("TELEGRAM_CHAT_ID", "42")
	t.Setenv("TELEGRAM_OWNER_ID", "")
	t.Setenv("TELEGRAM_TOPIC_ID", "")
	t.Setenv("GITHUB_POLL_INTERVAL", "30")
	t.Setenv("DATABASE_PATH", "data/state.db")
	cfg, err := Load(path)
	checkErr(t, err)
	if cfg.PollInterval != 30 || cfg.BotToken != "123:override" || cfg.GitHubTokens["GITHUB_TOKEN_TEST_ORG"] != "example" || cfg.DatabasePath != "data/state.db" {
		t.Fatal("unexpected configuration")
	}
	for _, entry := range []string{"TELEGRAM_CHAT_ID=-42", "GITHUB_POLL_INTERVAL=1", "GITHUB_POLL_INTERVAL=abc"} {
		if _, err := parse(map[string]string{"TELEGRAM_BOT_TOKEN": "123:dummy"}, []string{entry}); err == nil {
			t.Fatal("accepted invalid configuration")
		}
	}
}

func TestGroupConfiguration(t *testing.T) {
	for _, tc := range []struct {
		owner, chat, topic string
		valid              bool
	}{
		{"42", "-1001234567890", "", true},
		{"42", "-1001234567890", "12", true},
		{"42", "", "", true},
		{"42", "55", "", false},
		{"-42", "-55", "", false},
		{"42", "", "12", false},
		{"42", "-55", "-2", false},
		{"", "-55", "", false},
	} {
		cfg, err := parse(map[string]string{"TELEGRAM_BOT_TOKEN": "123:dummy", "TELEGRAM_OWNER_ID": tc.owner, "TELEGRAM_CHAT_ID": tc.chat, "TELEGRAM_TOPIC_ID": tc.topic}, nil)
		if (err == nil) != tc.valid {
			t.Fatalf("config %+v got %v", tc, err)
		}
		if tc.valid && (cfg.OwnerID != tc.owner || cfg.DefaultChat.ChatID != tc.chat) {
			t.Fatal("owner and destination mixed up")
		}
	}
}
