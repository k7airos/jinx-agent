package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	SchemaVersion  = "1"
	maxConfigBytes = 1 << 20
)

var (
	envNamePattern = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,127}$`)
	idPattern      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	modelIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./:@+-]{0,255}$`)
)

type Config struct {
	SchemaVersion string       `json:"schemaVersion"`
	Server        ServerConfig `json:"server"`
	LLM           LLMConfig    `json:"llm"`
	Skills        SkillsConfig `json:"skills"`
	Tools         ToolsConfig  `json:"tools"`
	Memory        MemoryConfig `json:"memory"`
}

type ServerConfig struct {
	ListenAddr      string `json:"listenAddr"`
	AuthTokenEnv    string `json:"authTokenEnv,omitempty"`
	ReadTimeoutSec  int    `json:"readTimeoutSec,omitempty"`
	WriteTimeoutSec int    `json:"writeTimeoutSec,omitempty"`
}

type ModelSpec struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type LLMConfig struct {
	BaseURL          string      `json:"baseURL"`
	APIKeyEnv        string      `json:"apiKeyEnv,omitempty"`
	DefaultModel     string      `json:"defaultModel"`
	DefaultMaxTokens int         `json:"defaultMaxTokens,omitempty"`
	TimeoutSec       int         `json:"timeoutSec,omitempty"`
	OmitToolChoice   bool        `json:"omitToolChoice,omitempty"`
	Models           []ModelSpec `json:"models,omitempty"`
}

type SkillsConfig struct {
	Dirs          []string `json:"dirs,omitempty"`
	OnDemand      bool     `json:"onDemand,omitempty"`
	MaxSkillBytes int      `json:"maxSkillBytes,omitempty"`
	MaxTotalBytes int      `json:"maxTotalBytes,omitempty"`
}

type ToolsConfig struct {
	MaxSteps    int               `json:"maxSteps,omitempty"`
	WebSearch   WebSearchConfig   `json:"webSearch"`
	WebFetch    WebFetchConfig    `json:"webFetch"`
	ReadOnlyMCP []MCPServerConfig `json:"readOnlyMCP,omitempty"`
}

type WebSearchConfig struct {
	Enabled    bool   `json:"enabled"`
	Provider   string `json:"provider,omitempty"`
	BaseURL    string `json:"baseURL,omitempty"`
	APIKeyEnv  string `json:"apiKeyEnv,omitempty"`
	MaxResults int    `json:"maxResults,omitempty"`
	TimeoutSec int    `json:"timeoutSec,omitempty"`
}

type WebFetchConfig struct {
	Enabled         bool   `json:"enabled"`
	TimeoutSec      int    `json:"timeoutSec,omitempty"`
	MaxBytes        int    `json:"maxBytes,omitempty"`
	MaxExcerptRunes int    `json:"maxExcerptRunes,omitempty"`
	UserAgent       string `json:"userAgent,omitempty"`
}

type MCPServerConfig struct {
	ID           string   `json:"id"`
	URL          string   `json:"url"`
	AuthTokenEnv string   `json:"authTokenEnv,omitempty"`
	AllowedTools []string `json:"allowedTools"`
	TimeoutSec   int      `json:"timeoutSec,omitempty"`
}

type MemoryConfig struct {
	Provider        string           `json:"provider,omitempty"`
	DefaultMode     string           `json:"defaultMode,omitempty"`
	RecallTimeoutMs int              `json:"recallTimeoutMs,omitempty"`
	MaxRecallItems  int              `json:"maxRecallItems,omitempty"`
	MaxRecallChars  int              `json:"maxRecallChars,omitempty"`
	Hindsight       HindsightConfig  `json:"hindsight"`
	File            FileMemoryConfig `json:"file"`
}

type FileMemoryConfig struct {
	Dir        string `json:"dir,omitempty"`
	WindowDays int    `json:"windowDays,omitempty"`
	MaxItems   int    `json:"maxItems,omitempty"`
	MaxRunes   int    `json:"maxRunes,omitempty"`
}

type HindsightConfig struct {
	BaseURL          string   `json:"baseURL,omitempty"`
	APIKeyEnv        string   `json:"apiKeyEnv,omitempty"`
	BankPrefix       string   `json:"bankPrefix,omitempty"`
	DefaultTags      []string `json:"defaultTags,omitempty"`
	BatchSize        int      `json:"batchSize,omitempty"`
	FlushIntervalSec int      `json:"flushIntervalSec,omitempty"`
	QueueSize        int      `json:"queueSize,omitempty"`
}

func LoadFile(path string) (Config, error) {
	file, err := os.Open(path)
	if err != nil {
		return Config{}, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxConfigBytes+1))
	if err != nil {
		return Config{}, err
	}
	if len(data) > maxConfigBytes {
		return Config{}, errors.New("config file exceeds 1 MiB limit")
	}
	cfg, err := Decode(data)
	if err != nil {
		return Config{}, err
	}
	baseDir := filepath.Dir(path)
	for i, dir := range cfg.Skills.Dirs {
		if !filepath.IsAbs(dir) {
			cfg.Skills.Dirs[i] = filepath.Clean(filepath.Join(baseDir, dir))
		}
	}
	return cfg, nil
}

func Decode(data []byte) (Config, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("decode config: %w", err)
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return Config{}, errors.New("trailing JSON data in config")
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c *Config) applyDefaults() {
	if strings.TrimSpace(c.Server.ListenAddr) == "" {
		c.Server.ListenAddr = "127.0.0.1:18100"
	}
	if c.Server.ReadTimeoutSec == 0 {
		c.Server.ReadTimeoutSec = 15
	}
	if c.Server.WriteTimeoutSec == 0 {
		c.Server.WriteTimeoutSec = 120
	}
	if c.LLM.DefaultMaxTokens == 0 {
		c.LLM.DefaultMaxTokens = 2048
	}
	if c.LLM.TimeoutSec == 0 {
		c.LLM.TimeoutSec = 60
	}
	if c.Skills.MaxSkillBytes == 0 {
		c.Skills.MaxSkillBytes = 16384
	}
	if c.Skills.MaxTotalBytes == 0 {
		c.Skills.MaxTotalBytes = 32768
	}
	if c.Tools.MaxSteps == 0 {
		c.Tools.MaxSteps = 3
	}
	if c.Tools.WebSearch.Provider == "" {
		c.Tools.WebSearch.Provider = "disabled"
	}
	if c.Tools.WebSearch.MaxResults == 0 {
		c.Tools.WebSearch.MaxResults = 5
	}
	if c.Tools.WebSearch.TimeoutSec == 0 {
		c.Tools.WebSearch.TimeoutSec = 15
	}
	if c.Tools.WebFetch.TimeoutSec == 0 {
		c.Tools.WebFetch.TimeoutSec = 15
	}
	if c.Tools.WebFetch.MaxBytes == 0 {
		c.Tools.WebFetch.MaxBytes = 262144
	}
	if c.Tools.WebFetch.MaxExcerptRunes == 0 {
		c.Tools.WebFetch.MaxExcerptRunes = 8000
	}
	if strings.TrimSpace(c.Tools.WebFetch.UserAgent) == "" {
		c.Tools.WebFetch.UserAgent = "jinx-agent/0.1 (read-only)"
	}
	for i := range c.Tools.ReadOnlyMCP {
		if c.Tools.ReadOnlyMCP[i].TimeoutSec == 0 {
			c.Tools.ReadOnlyMCP[i].TimeoutSec = 15
		}
	}
	if c.Memory.Provider == "" {
		c.Memory.Provider = "none"
	}
	if c.Memory.DefaultMode == "" {
		c.Memory.DefaultMode = "none"
	}
	if c.Memory.RecallTimeoutMs == 0 {
		c.Memory.RecallTimeoutMs = 500
	}
	if c.Memory.MaxRecallItems == 0 {
		c.Memory.MaxRecallItems = 8
	}
	if c.Memory.MaxRecallChars == 0 {
		c.Memory.MaxRecallChars = 4000
	}
	if c.Memory.Hindsight.BatchSize == 0 {
		c.Memory.Hindsight.BatchSize = 10
	}
	if c.Memory.Hindsight.FlushIntervalSec == 0 {
		c.Memory.Hindsight.FlushIntervalSec = 10
	}
	if c.Memory.Hindsight.QueueSize == 0 {
		c.Memory.Hindsight.QueueSize = 128
	}
	if c.Memory.File.WindowDays == 0 {
		c.Memory.File.WindowDays = 7
	}
	if c.Memory.File.MaxItems == 0 {
		c.Memory.File.MaxItems = 8
	}
	if c.Memory.File.MaxRunes == 0 {
		c.Memory.File.MaxRunes = 2400
	}
}

func (c Config) Validate() error {
	if c.SchemaVersion != SchemaVersion {
		return fmt.Errorf("unsupported schemaVersion %q", c.SchemaVersion)
	}
	if err := validateLoopbackListen(c.Server.ListenAddr); err != nil {
		return fmt.Errorf("server.listenAddr: %w", err)
	}
	if err := validateEnvName("server.authTokenEnv", c.Server.AuthTokenEnv); err != nil {
		return err
	}
	if c.Server.ReadTimeoutSec < 1 || c.Server.ReadTimeoutSec > 300 || c.Server.WriteTimeoutSec < 1 || c.Server.WriteTimeoutSec > 600 {
		return errors.New("server timeouts out of range")
	}
	if err := validateHTTPURL("llm.baseURL", c.LLM.BaseURL, false); err != nil {
		return err
	}
	if err := validateEnvName("llm.apiKeyEnv", c.LLM.APIKeyEnv); err != nil {
		return err
	}
	if c.LLM.DefaultModel != "" && !modelIDPattern.MatchString(c.LLM.DefaultModel) {
		return errors.New("llm.defaultModel has invalid format")
	}
	if c.LLM.DefaultMaxTokens < 1 || c.LLM.DefaultMaxTokens > 65536 {
		return errors.New("llm.defaultMaxTokens must be 1..65536")
	}
	if c.LLM.TimeoutSec < 1 || c.LLM.TimeoutSec > 600 {
		return errors.New("llm.timeoutSec must be 1..600")
	}
	seenModels := map[string]bool{}
	for _, m := range c.LLM.Models {
		if !modelIDPattern.MatchString(m.ID) || strings.TrimSpace(m.Label) == "" || seenModels[m.ID] {
			return fmt.Errorf("invalid or duplicate llm.models entry %q", m.ID)
		}
		seenModels[m.ID] = true
	}
	if c.Skills.MaxSkillBytes < 256 || c.Skills.MaxSkillBytes > 131072 || c.Skills.MaxTotalBytes < c.Skills.MaxSkillBytes || c.Skills.MaxTotalBytes > 262144 {
		return errors.New("skills byte limits out of range")
	}
	if c.Tools.MaxSteps < 1 || c.Tools.MaxSteps > 5 {
		return errors.New("tools.maxSteps must be 1..5")
	}
	switch c.Tools.WebSearch.Provider {
	case "disabled", "tavily", "brave", "searxng", "duckduckgo":
	default:
		return fmt.Errorf("unsupported tools.webSearch.provider %q", c.Tools.WebSearch.Provider)
	}
	if err := validateEnvName("tools.webSearch.apiKeyEnv", c.Tools.WebSearch.APIKeyEnv); err != nil {
		return err
	}
	if c.Tools.WebSearch.BaseURL != "" {
		if err := validateHTTPURL("tools.webSearch.baseURL", c.Tools.WebSearch.BaseURL, false); err != nil {
			return err
		}
	}
	if c.Tools.WebSearch.Enabled && c.Tools.WebSearch.Provider == "searxng" && c.Tools.WebSearch.BaseURL == "" {
		return errors.New("tools.webSearch.baseURL required for searxng")
	}
	if c.Tools.WebSearch.MaxResults < 1 || c.Tools.WebSearch.MaxResults > 10 || c.Tools.WebSearch.TimeoutSec < 1 || c.Tools.WebSearch.TimeoutSec > 60 {
		return errors.New("tools.webSearch limits out of range")
	}
	if c.Tools.WebFetch.TimeoutSec < 1 || c.Tools.WebFetch.TimeoutSec > 60 || c.Tools.WebFetch.MaxBytes < 1024 || c.Tools.WebFetch.MaxBytes > 2<<20 || c.Tools.WebFetch.MaxExcerptRunes < 256 || c.Tools.WebFetch.MaxExcerptRunes > 32000 {
		return errors.New("tools.webFetch limits out of range")
	}
	seenMCP := map[string]bool{}
	for _, srv := range c.Tools.ReadOnlyMCP {
		if !idPattern.MatchString(srv.ID) || seenMCP[srv.ID] {
			return fmt.Errorf("invalid or duplicate tools.readOnlyMCP id %q", srv.ID)
		}
		seenMCP[srv.ID] = true
		if err := validateHTTPURL("tools.readOnlyMCP.url", srv.URL, false); err != nil {
			return err
		}
		if err := validateEnvName("tools.readOnlyMCP.authTokenEnv", srv.AuthTokenEnv); err != nil {
			return err
		}
		if len(srv.AllowedTools) == 0 || len(srv.AllowedTools) > 32 {
			return fmt.Errorf("tools.readOnlyMCP[%s].allowedTools must have 1..32 entries", srv.ID)
		}
		for _, toolName := range srv.AllowedTools {
			if !idPattern.MatchString(toolName) {
				return fmt.Errorf("invalid mcp allowed tool %q", toolName)
			}
		}
		if srv.TimeoutSec < 1 || srv.TimeoutSec > 60 {
			return fmt.Errorf("tools.readOnlyMCP[%s].timeoutSec must be 1..60", srv.ID)
		}
	}
	switch c.Memory.Provider {
	case "none", "hindsight", "file":
	default:
		return fmt.Errorf("unsupported memory.provider %q", c.Memory.Provider)
	}
	switch c.Memory.DefaultMode {
	case "none", "read_only", "read_write":
	default:
		return fmt.Errorf("unsupported memory.defaultMode %q", c.Memory.DefaultMode)
	}
	if c.Memory.RecallTimeoutMs < 50 || c.Memory.RecallTimeoutMs > 10000 || c.Memory.MaxRecallItems < 1 || c.Memory.MaxRecallItems > 50 || c.Memory.MaxRecallChars < 200 || c.Memory.MaxRecallChars > 32000 {
		return errors.New("memory limits out of range")
	}
	if c.Memory.Provider == "hindsight" {
		if err := validateHTTPURL("memory.hindsight.baseURL", c.Memory.Hindsight.BaseURL, false); err != nil {
			return err
		}
		if err := validateEnvName("memory.hindsight.apiKeyEnv", c.Memory.Hindsight.APIKeyEnv); err != nil {
			return err
		}
		if c.Memory.Hindsight.BatchSize < 1 || c.Memory.Hindsight.BatchSize > 100 || c.Memory.Hindsight.FlushIntervalSec < 1 || c.Memory.Hindsight.FlushIntervalSec > 300 || c.Memory.Hindsight.QueueSize < 1 || c.Memory.Hindsight.QueueSize > 4096 {
			return errors.New("memory.hindsight batch/queue settings out of range")
		}
	}
	if c.Memory.Provider == "file" {
		dir := strings.TrimSpace(c.Memory.File.Dir)
		if dir == "" || !filepath.IsAbs(dir) || strings.ContainsRune(dir, 0) {
			return errors.New("memory.file.dir must be a non-empty absolute path")
		}
		if c.Memory.File.WindowDays < 1 || c.Memory.File.WindowDays > 30 {
			return errors.New("memory.file.windowDays must be 1..30")
		}
		if c.Memory.File.MaxItems < 1 || c.Memory.File.MaxItems > 50 {
			return errors.New("memory.file.maxItems must be 1..50")
		}
		if c.Memory.File.MaxRunes < 200 || c.Memory.File.MaxRunes > 32000 {
			return errors.New("memory.file.maxRunes must be 200..32000")
		}
	}
	return nil
}

func validateLoopbackListen(addr string) error {
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return errors.New("must be host:port")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return errors.New("invalid port")
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return errors.New("must bind to loopback address")
	}
	return nil
}

func validateHTTPURL(field, raw string, loopbackOnly bool) error {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil {
		return fmt.Errorf("%s must be a valid http(s) URL without credentials", field)
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("%s must not include query or fragment", field)
	}
	if loopbackOnly {
		host := parsed.Hostname()
		if !strings.EqualFold(host, "localhost") {
			ip := net.ParseIP(host)
			if ip == nil || !ip.IsLoopback() {
				return fmt.Errorf("%s must be a loopback URL", field)
			}
		}
	}
	return nil
}

func validateEnvName(field, name string) error {
	if name == "" {
		return nil
	}
	if !envNamePattern.MatchString(name) {
		return fmt.Errorf("%s must be a valid environment variable name", field)
	}
	return nil
}
