package config

import "testing"

func TestLoadWatcher(t *testing.T) {
	t.Setenv("GHN_GITHUB_TOKEN", "token")
	t.Setenv("GHN_GOTIFY_URL", "https://gotify.example.com")
	t.Setenv("GHN_GOTIFY_TOKEN", "app")
	cfg, err := LoadWatcher()
	if err != nil || len(cfg.Notifier) != 1 {
		t.Fatalf("got %+v, %v", cfg, err)
	}

	for name, value := range map[string]string{
		"GHN_GOTIFY_TOKEN":    "",
		"GHN_GOTIFY_PRIORITY": "high",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, value)
			if _, err := LoadWatcher(); err == nil {
				t.Errorf("%s=%q: expected an error", name, value)
			}
		})
	}
}
