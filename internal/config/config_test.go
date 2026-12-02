package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDecodeValidAndDefaults(t *testing.T) {
	raw := `{"schemaVersion":"1","llm":{"baseURL":"http://127.0.0.1:3425","defaultModel":"group/cheap-first"}}`
	cfg, err := Decode([]byte(raw))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Server.ListenAddr != "127.0.0.1:18100" || cfg.LLM.DefaultMaxTokens != 2048 || cfg.Tools.MaxSteps != 3 || cfg.Memory.Provider != "none" {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
}

func TestDecodeRejectsInvalidConfigs(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"bad_schema", `{"schemaVersion":"2","llm":{"baseURL":"http://127.0.0.1:3425"}}`},
		{"unknown_field", `{"schemaVersion":"1","extra":1,"llm":{"baseURL":"http://127.0.0.1:3425"}}`},
		{"trailing_json", `{"schemaVersion":"1","llm":{"baseURL":"http://127.0.0.1:3425"}}{}`},
		{"non_loopback_listen", `{"schemaVersion":"1","server":{"listenAddr":"0.0.0.0:18100"},"llm":{"baseURL":"http://127.0.0.1:3425"}}`},
		{"bad_env_name", `{"schemaVersion":"1","llm":{"baseURL":"http://127.0.0.1:3425","apiKeyEnv":"sk-plaintext-secret"}}`},
		{"max_steps_too_high", `{"schemaVersion":"1","llm":{"baseURL":"http://127.0.0.1:3425"},"tools":{"maxSteps":9}}`},
		{"searxng_missing_url", `{"schemaVersion":"1","llm":{"baseURL":"http://127.0.0.1:3425"},"tools":{"webSearch":{"enabled":true,"provider":"searxng"}}}`},
		{"hindsight_missing_url", `{"schemaVersion":"1","llm":{"baseURL":"http://127.0.0.1:3425"},"memory":{"provider":"hindsight"}}`},
		{"bad_mcp_empty_tools", `{"schemaVersion":"1","llm":{"baseURL":"http://127.0.0.1:3425"},"tools":{"readOnlyMCP":[{"id":"m1","url":"http://127.0.0.1:9000","allowedTools":[]}]}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Decode([]byte(tc.raw)); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestLoadFileResolvesRelativeSkillDirs(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent.json")
	raw := `{"schemaVersion":"1","llm":{"baseURL":"http://127.0.0.1:3425","defaultModel":"demo"},"skills":{"dirs":["./skills"]}}`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Skills.Dirs) != 1 || cfg.Skills.Dirs[0] != filepath.Join(dir, "skills") || !strings.HasPrefix(cfg.Skills.Dirs[0], dir) {
		t.Fatalf("unexpected resolved dir: %v", cfg.Skills.Dirs)
	}
}
