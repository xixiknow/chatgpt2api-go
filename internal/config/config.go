package config

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

type Config struct {
	APIKey         string          `yaml:"api-key" json:"-"`
	DatabaseURL    string          `yaml:"-" json:"-"`
	BaseURL        string          `yaml:"base_url" json:"base_url"`
	Proxy          string          `yaml:"proxy" json:"proxy"`
	SystemPrompt   string          `yaml:"global_system_prompt" json:"global_system_prompt"`
	DefaultModel   string          `yaml:"default_upstream_model_name" json:"default_upstream_model_name"`
	ThinkingEffort string          `yaml:"default_thinking_effort" json:"default_thinking_effort"`
	ImageModelName string               `yaml:"image_model_name" json:"image_model_name"`
	ModelCatalog   ModelCatalogSettings `yaml:"model_catalog" json:"model_catalog"`
	Account        AccountSettings      `yaml:"account" json:"account"`
	Image          ImageSettings    `yaml:"image" json:"image"`
	ProxyRuntime   ProxyRuntime        `yaml:"proxy_runtime" json:"proxy_runtime"`
	ProxyPool      ProxyPoolSettings   `yaml:"proxy_pool" json:"proxy_pool"`
	AuthService    AuthServiceSettings `yaml:"auth_service" json:"auth_service"`
	Cache          CacheSettings       `yaml:"chat_completion_cache" json:"chat_completion_cache"`
	Security       SecuritySettings `yaml:"security" json:"security"`
	Backup         BackupSettings   `yaml:"backup" json:"backup"`
	MaxUploadMB    int64            `yaml:"max_upload_mb" json:"max_upload_mb"`
	Port           string          `yaml:"-" json:"-"`
	Bind           string          `yaml:"-" json:"-"`
	Version        string          `yaml:"-" json:"-"`
	path           string
	raw            map[string]any
	mu             sync.RWMutex
}

// 未配置对外生图模型名称时使用的默认模型
const defaultImageModelName = "gpt-image-2.6-sunburst"

const (
	DefaultModelCatalogRemoteURL = "https://raw.githubusercontent.com/Wei-Shaw/model-price-repo/main/model_prices_and_context_window.json"
	DefaultModelCatalogHashURL   = "https://raw.githubusercontent.com/Wei-Shaw/model-price-repo/main/model_prices_and_context_window.sha256"
)

type CustomImageModel struct {
	ID          string `yaml:"id" json:"id"`
	DisplayName string `yaml:"display_name,omitempty" json:"display_name,omitempty"`
}

type ModelCatalogSettings struct {
	RemoteURL           string             `yaml:"remote_url" json:"remote_url"`
	HashURL             string             `yaml:"hash_url" json:"hash_url"`
	SyncIntervalMinutes int                `yaml:"sync_interval_minutes" json:"sync_interval_minutes"`
	IncludeDated        bool               `yaml:"include_dated" json:"include_dated"`
	StrictAllowlist     bool               `yaml:"strict_allowlist" json:"strict_allowlist"`
	Configured          bool               `yaml:"configured" json:"configured"`
	EnabledModels       []string           `yaml:"enabled_models" json:"enabled_models"`
	CustomModels        []CustomImageModel `yaml:"custom_models" json:"custom_models"`
}

func DefaultModelCatalogSettings() ModelCatalogSettings {
	return ModelCatalogSettings{
		RemoteURL:           DefaultModelCatalogRemoteURL,
		HashURL:             DefaultModelCatalogHashURL,
		SyncIntervalMinutes: 60,
		IncludeDated:        false,
		StrictAllowlist:     true,
		Configured:          false,
		EnabledModels:       []string{},
		CustomModels:        []CustomImageModel{},
	}
}

func normalizeModelCatalog(s ModelCatalogSettings) ModelCatalogSettings {
	if s.SyncIntervalMinutes < 0 {
		s.SyncIntervalMinutes = 60
	}
	if s.EnabledModels == nil {
		s.EnabledModels = []string{}
	}
	seen := make(map[string]bool, len(s.EnabledModels))
	cleaned := make([]string, 0, len(s.EnabledModels))
	for _, item := range s.EnabledModels {
		id := strings.ToLower(strings.TrimSpace(item))
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		cleaned = append(cleaned, id)
	}
	s.EnabledModels = cleaned

	if s.CustomModels == nil {
		s.CustomModels = []CustomImageModel{}
	}
	customSeen := make(map[string]bool, len(s.CustomModels))
	cleanedCustom := make([]CustomImageModel, 0, len(s.CustomModels))
	for _, item := range s.CustomModels {
		id := strings.ToLower(strings.TrimSpace(item.ID))
		if id == "" || customSeen[id] {
			continue
		}
		customSeen[id] = true
		cleanedCustom = append(cleanedCustom, CustomImageModel{
			ID:          id,
			DisplayName: strings.TrimSpace(item.DisplayName),
		})
	}
	s.CustomModels = cleanedCustom
	return s
}

// ModelCatalogSnapshot returns a concurrency-safe copy of ModelCatalog settings.
func (c *Config) ModelCatalogSnapshot() ModelCatalogSettings {
	c.mu.RLock()
	defer c.mu.RUnlock()
	s := c.ModelCatalog
	if !s.Configured && s.RemoteURL == "" && s.HashURL == "" && s.SyncIntervalMinutes == 0 && len(s.EnabledModels) == 0 && len(s.CustomModels) == 0 && !s.IncludeDated && !s.StrictAllowlist {
		return DefaultModelCatalogSettings()
	}
	s.EnabledModels = append([]string(nil), s.EnabledModels...)
	s.CustomModels = append([]CustomImageModel(nil), s.CustomModels...)
	return normalizeModelCatalog(s)
}

type AccountSettings struct {
	RefreshIntervalMinute int  `yaml:"refresh_interval_minute" json:"refresh_interval_minute"`
	AutoRemoveInvalid     bool `yaml:"auto_remove_invalid" json:"auto_remove_invalid"`
	AutoRemoveRateLimited bool `yaml:"auto_remove_rate_limited" json:"auto_remove_rate_limited"`
	RemoveConversation    bool `yaml:"remove_conversation_after_result" json:"remove_conversation_after_result"`
}

type ImageSettings struct {
	RetentionDays            int             `yaml:"retention_days" json:"retention_days"`
	CleanupProtectGallery    bool            `yaml:"cleanup_protect_gallery" json:"cleanup_protect_gallery"`
	CleanupProtectUserImages bool            `yaml:"cleanup_protect_user_images" json:"cleanup_protect_user_images"`
	PollTimeoutSeconds       int             `yaml:"poll_timeout_secs" json:"poll_timeout_secs"`
	PollIntervalSeconds      float64         `yaml:"poll_interval_secs" json:"poll_interval_secs"`
	PollInitialWaitSeconds   float64         `yaml:"poll_initial_wait_secs" json:"poll_initial_wait_secs"`
	AccountConcurrency       int             `yaml:"account_concurrency" json:"account_concurrency"`
	AccountRetries           int             `yaml:"account_retries" json:"account_retries"`
	MaxConcurrency           int             `yaml:"max_concurrency" json:"max_concurrency"`
	PreflightQuotaCheck      bool            `yaml:"preflight_quota_check" json:"preflight_quota_check"`
	CodexModel               string          `yaml:"codex_model" json:"codex_model"`
	CodexImageModel          string          `yaml:"codex_image_model" json:"codex_image_model"`
	MinFreeMB                int             `yaml:"min_free_mb" json:"min_free_mb"`
	Storage                  ImageStorage    `yaml:"storage" json:"storage"`
	Upscale                  UpscaleSettings `yaml:"upscale" json:"upscale"`
}

type UpscaleSettings struct {
	Engine          string  `yaml:"engine" json:"engine"`
	FallbackBuiltin bool    `yaml:"fallback_builtin" json:"fallback_builtin"`
	HTTPURL         string  `yaml:"http_url" json:"http_url"`
	HTTPAPIKey      string  `yaml:"http_api_key" json:"-"`
	HTTPModel       string  `yaml:"http_model" json:"http_model"`
	TimeoutSeconds  int     `yaml:"timeout_secs" json:"timeout_secs"`
	CLIPath         string  `yaml:"cli_path" json:"cli_path"`
	CLIModel        string  `yaml:"cli_model" json:"cli_model"`
	CLIArgs         string  `yaml:"cli_args" json:"cli_args"`
	BuiltinSharpen  float64 `yaml:"builtin_sharpen" json:"builtin_sharpen"`
	MaxConcurrency  int     `yaml:"max_concurrency" json:"max_concurrency"`
}

type SecuritySettings struct {
	SensitiveWords []string         `yaml:"sensitive_words" json:"sensitive_words"`
	AIReview       AIReviewSettings `yaml:"ai_review" json:"ai_review"`
}

type AIReviewSettings struct {
	Enabled bool   `yaml:"enabled" json:"enabled"`
	BaseURL string `yaml:"base_url" json:"base_url"`
	APIKey  string `yaml:"api_key" json:"-"`
	Model   string `yaml:"model" json:"model"`
	Prompt  string `yaml:"prompt" json:"prompt"`
}

type BackupSettings struct {
	Enabled         bool                  `yaml:"enabled" json:"enabled"`
	Provider        string                `yaml:"provider" json:"provider"`
	AccountID       string                `yaml:"account_id" json:"account_id"`
	Endpoint        string                `yaml:"endpoint" json:"endpoint"`
	AccessKeyID     string                `yaml:"access_key_id" json:"access_key_id"`
	SecretAccessKey string                `yaml:"secret_access_key" json:"-"`
	Bucket          string                `yaml:"bucket" json:"bucket"`
	Prefix          string                `yaml:"prefix" json:"prefix"`
	IntervalMinutes int                   `yaml:"interval_minutes" json:"interval_minutes"`
	RotationKeep    int                   `yaml:"rotation_keep" json:"rotation_keep"`
	Encrypt         bool                  `yaml:"encrypt" json:"encrypt"`
	Passphrase      string                `yaml:"passphrase" json:"-"`
	Include         BackupIncludeSettings `yaml:"include" json:"include"`
}

type BackupIncludeSettings struct {
	Config        bool `yaml:"config" json:"config"`
	Accounts      bool `yaml:"accounts" json:"accounts"`
	APIKeys       bool `yaml:"api_keys" json:"api_keys"`
	Conversations bool `yaml:"conversations" json:"conversations"`
	Gallery       bool `yaml:"gallery" json:"gallery"`
	CDKs          bool `yaml:"cdks" json:"cdks"`
	Logs          bool `yaml:"logs" json:"logs"`
	Images        bool `yaml:"images" json:"images"`
}

type ImageStorage struct {
	Enabled        bool   `yaml:"enabled" json:"enabled"`
	Mode           string `yaml:"mode" json:"mode"`
	WebDAVURL      string `yaml:"webdav_url" json:"webdav_url"`
	WebDAVUsername string `yaml:"webdav_username" json:"webdav_username"`
	WebDAVPassword string `yaml:"webdav_password" json:"-"`
	WebDAVRootPath string `yaml:"webdav_root_path" json:"webdav_root_path"`
	PublicBaseURL  string `yaml:"public_base_url" json:"public_base_url"`
}

type ProxyRuntime struct {
	Enabled          bool              `yaml:"enabled" json:"enabled"`
	EgressMode       string            `yaml:"egress_mode" json:"egress_mode"`
	ProxyURL         string            `yaml:"proxy_url" json:"proxy_url"`
	ResourceProxyURL string            `yaml:"resource_proxy_url" json:"resource_proxy_url"`
	Clearance        ClearanceSettings `yaml:"clearance" json:"clearance"`
}

type ClearanceSettings struct {
	Mode            string `yaml:"mode" json:"mode"`
	CFCookies       string `yaml:"cf_cookies" json:"-"`
	CFClearance     string `yaml:"cf_clearance" json:"-"`
	UserAgent       string `yaml:"user_agent" json:"user_agent"`
	FlareSolverrURL string `yaml:"flaresolverr_url" json:"flaresolverr_url"`
	TimeoutSeconds  int    `yaml:"timeout_sec" json:"timeout_sec"`
	RefreshInterval int    `yaml:"refresh_interval" json:"refresh_interval"`
}

type ProxyPoolSettings struct {
	ProbeIntervalMinutes int    `yaml:"probe_interval_min" json:"probe_interval_min"`
	ProbeTimeoutSeconds  int    `yaml:"probe_timeout_sec" json:"probe_timeout_sec"`
	MaxFailures          int    `yaml:"max_failures" json:"max_failures"`
	DefaultEntryProxy    string `yaml:"default_entry_proxy" json:"default_entry_proxy"`
}

type AutoReloginSettings struct {
	Enabled         bool `yaml:"enabled" json:"enabled"`
	CooldownMinutes int  `yaml:"cooldown_minutes" json:"cooldown_minutes"`
	MaxFailures     int  `yaml:"max_failures" json:"max_failures"`
	ExpiringHours   int  `yaml:"expiring_hours" json:"expiring_hours"`
}

type AuthServiceSettings struct {
	BaseURL         string              `yaml:"base_url" json:"base_url"`
	ServiceToken    string              `yaml:"service_token" json:"-"`
	DefaultMode     string              `yaml:"default_mode" json:"default_mode"`
	WorkspacePolicy string              `yaml:"workspace_policy" json:"workspace_policy"`
	AllowDirect     bool                `yaml:"allow_direct" json:"allow_direct"`
	TimeoutSeconds  int                 `yaml:"timeout_secs" json:"timeout_secs"`
	MaxConcurrency  int                 `yaml:"max_concurrency" json:"max_concurrency"`
	AutoRelogin     AutoReloginSettings `yaml:"auto_relogin" json:"auto_relogin"`
}

func DefaultProxyPoolSettings() ProxyPoolSettings {
	return ProxyPoolSettings{
		ProbeIntervalMinutes: 10,
		ProbeTimeoutSeconds:  10,
		MaxFailures:          2,
	}
}

func DefaultAuthServiceSettings() AuthServiceSettings {
	return AuthServiceSettings{
		DefaultMode:     "codex",
		WorkspacePolicy: "auto",
		AllowDirect:     false,
		TimeoutSeconds:  300,
		MaxConcurrency:  4,
		AutoRelogin: AutoReloginSettings{
			Enabled:         true,
			CooldownMinutes: 30,
			MaxFailures:     3,
			ExpiringHours:   24,
		},
	}
}

func normalizeProxyPool(s ProxyPoolSettings) ProxyPoolSettings {
	if s.ProbeIntervalMinutes < 0 {
		s.ProbeIntervalMinutes = 10
	}
	if s.ProbeTimeoutSeconds < 2 {
		s.ProbeTimeoutSeconds = 10
	}
	if s.ProbeTimeoutSeconds > 60 {
		s.ProbeTimeoutSeconds = 60
	}
	if s.MaxFailures < 1 {
		s.MaxFailures = 2
	}
	if s.MaxFailures > 20 {
		s.MaxFailures = 20
	}
	s.DefaultEntryProxy = strings.TrimSpace(s.DefaultEntryProxy)
	return s
}

func normalizeAuthService(s AuthServiceSettings) AuthServiceSettings {
	s.BaseURL = strings.TrimRight(strings.TrimSpace(s.BaseURL), "/")
	s.ServiceToken = strings.TrimSpace(s.ServiceToken)
	if s.DefaultMode != "session" && s.DefaultMode != "codex" {
		s.DefaultMode = "codex"
	}
	switch s.WorkspacePolicy {
	case "auto", "prefer_organization", "prefer_personal":
	default:
		s.WorkspacePolicy = "auto"
	}
	if s.TimeoutSeconds < 95 {
		s.TimeoutSeconds = 300
	}
	if s.TimeoutSeconds > 540 {
		s.TimeoutSeconds = 540
	}
	if s.MaxConcurrency < 1 {
		s.MaxConcurrency = 4
	}
	if s.MaxConcurrency > 512 {
		s.MaxConcurrency = 512
	}
	if s.AutoRelogin.CooldownMinutes < 1 {
		s.AutoRelogin.CooldownMinutes = 30
	}
	if s.AutoRelogin.MaxFailures < 1 {
		s.AutoRelogin.MaxFailures = 3
	}
	if s.AutoRelogin.ExpiringHours < 1 {
		s.AutoRelogin.ExpiringHours = 24
	}
	return s
}

func (c *Config) ProxyPoolSnapshot() ProxyPoolSettings {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return normalizeProxyPool(c.ProxyPool)
}

func (c *Config) AuthServiceSnapshot() AuthServiceSettings {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return normalizeAuthService(c.AuthService)
}

type CacheSettings struct {
	Enabled                bool `yaml:"enabled" json:"enabled"`
	TTLSeconds             int  `yaml:"ttl_seconds" json:"ttl_seconds"`
	MaxEntries             int  `yaml:"max_entries" json:"max_entries"`
	StreamCache            bool `yaml:"stream_cache" json:"stream_cache"`
	NormalizeMessages      bool `yaml:"normalize_messages" json:"normalize_messages"`
	DropAdjacentDuplicates bool `yaml:"drop_adjacent_duplicates" json:"drop_adjacent_duplicates"`
	DropAssistantHistory   bool `yaml:"drop_assistant_history" json:"drop_assistant_history"`
}

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	cfg := &Config{
		DefaultModel: "auto", ThinkingEffort: "auto", MaxUploadMB: 50, Port: "3000", Version: "0.0.0", path: path, raw: map[string]any{},
		ModelCatalog: DefaultModelCatalogSettings(),
		Account:      AccountSettings{RefreshIntervalMinute: 5, AutoRemoveInvalid: true},
		Image: ImageSettings{
			RetentionDays: 30, CleanupProtectGallery: true, CleanupProtectUserImages: true,
			PollTimeoutSeconds: 300, PollIntervalSeconds: 5, PollInitialWaitSeconds: 10,
			AccountConcurrency: 3, AccountRetries: 2, MaxConcurrency: 1000, PreflightQuotaCheck: false,
			CodexModel: "gpt-6-luna", CodexImageModel: defaultImageModelName, MinFreeMB: 500,
			Storage: ImageStorage{Mode: "local", WebDAVRootPath: "chatgpt2api/images"},
			Upscale: UpscaleSettings{Engine: "auto", FallbackBuiltin: true, TimeoutSeconds: 120, CLIModel: "realesrgan-x4plus", BuiltinSharpen: 0.65, MaxConcurrency: 0},
		},
		Cache:       CacheSettings{Enabled: true, TTLSeconds: 60, MaxEntries: 256, StreamCache: true, NormalizeMessages: true, DropAdjacentDuplicates: true},
		ProxyPool:   DefaultProxyPoolSettings(),
		AuthService: DefaultAuthServiceSettings(),
		Backup: BackupSettings{
			Provider: "cloudflare_r2", Prefix: "backups", IntervalMinutes: 360, RotationKeep: 10,
			Include: BackupIncludeSettings{Config: true, Accounts: true, APIKeys: true, Conversations: true, Gallery: true, CDKs: true},
		},
	}
	if len(data) > 0 {
		if err := yaml.Unmarshal(data, cfg); err != nil {
			return nil, err
		}
		if err := yaml.Unmarshal(data, &cfg.raw); err != nil {
			return nil, err
		}
	}
	if cfg.ImageModelName == "" {
		cfg.ImageModelName = defaultImageModelName
	}
	cfg.ModelCatalog = normalizeModelCatalog(cfg.ModelCatalog)
	cfg.ProxyPool = normalizeProxyPool(cfg.ProxyPool)
	cfg.AuthService = normalizeAuthService(cfg.AuthService)
	if value := strings.TrimSpace(os.Getenv("CODEX_AUTH_SERVICE_URL")); value != "" && cfg.AuthService.BaseURL == "" {
		cfg.AuthService.BaseURL = strings.TrimRight(value, "/")
	}
	if value := strings.TrimSpace(os.Getenv("CODEX_AUTH_SERVICE_TOKEN")); value != "" && cfg.AuthService.ServiceToken == "" {
		cfg.AuthService.ServiceToken = value
	}
	cfg.DatabaseURL = os.Getenv("DATABASE_URL")
	if cfg.DatabaseURL == "" {
		cfg.DatabaseURL = "sqlite:///" + filepath.Join("data", "chatgpt2api.db")
	}
	if value := os.Getenv("CHATGPT2API_AUTH_KEY"); value != "" {
		cfg.APIKey = value
	}
	if value := os.Getenv("PORT"); value != "" {
		cfg.Port = value
	}
	// 监听地址。默认空 = 监听全部网卡(0.0.0.0)，与历史行为一致。
	// 需要收紧到回环时设 BIND_ADDR=127.0.0.1；端口仍由 PORT 决定，不要写进 BIND_ADDR。
	if value := strings.TrimSpace(os.Getenv("BIND_ADDR")); value != "" {
		if err := validateBind(value); err != nil {
			return nil, err
		}
		cfg.Bind = value
	}
	if data, err := os.ReadFile("VERSION"); err == nil && strings.TrimSpace(string(data)) != "" {
		cfg.Version = strings.TrimSpace(string(data))
	}
	if cfg.APIKey == "" {
		return nil, errors.New("请先在 config.yaml 或 CHATGPT2API_AUTH_KEY 中设置管理员密钥")
	}
	return cfg, nil
}

// validateBind 只接受裸的监听地址（IP 或主机名），端口必须通过 PORT 配置。
// 否则 net.JoinHostPort 会把 "127.0.0.1:8080" 当成主机名，启动时只报难以理解的解析错误。
func validateBind(value string) error {
	if _, err := netip.ParseAddr(value); err == nil {
		return nil
	}
	if strings.ContainsAny(value, ":/[]") {
		return fmt.Errorf("BIND_ADDR 只填写监听地址（IP 或主机名），不要包含端口或方括号；端口请用 PORT 配置：%q", value)
	}
	if strings.ContainsAny(value, " \t\r\n%") {
		return fmt.Errorf("BIND_ADDR 不是合法的监听地址：%q", value)
	}
	return nil
}

func (c *Config) Public() map[string]any {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.publicLocked()
}

func (c *Config) Update(values map[string]any) (map[string]any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	image, _ := c.raw["image"].(map[string]any)
	if image == nil {
		image = map[string]any{}
	}
	account, _ := c.raw["account"].(map[string]any)
	if account == nil {
		account = map[string]any{}
	}
	imageFields := map[string]string{
		"image_retention_days":         "retention_days",
		"cleanup_protect_gallery":      "cleanup_protect_gallery",
		"cleanup_protect_user_images":  "cleanup_protect_user_images",
		"image_poll_timeout_secs":      "poll_timeout_secs",
		"image_poll_interval_secs":     "poll_interval_secs",
		"image_poll_initial_wait_secs": "poll_initial_wait_secs",
		"image_account_concurrency":    "account_concurrency",
		"image_account_retries":        "account_retries",
		"image_max_concurrency":        "max_concurrency",
		"image_preflight_quota_check":  "preflight_quota_check",
		"image_codex_model":            "codex_model",
		"image_codex_image_model":      "codex_image_model",
		"image_min_free_mb":            "min_free_mb",
	}
	accountFields := map[string]string{
		"refresh_account_interval_minute":    "refresh_interval_minute",
		"auto_remove_invalid_accounts":       "auto_remove_invalid",
		"auto_remove_rate_limited_accounts":  "auto_remove_rate_limited",
		"remove_conversation_after_result":   "remove_conversation_after_result",
	}
	for field, key := range imageFields {
		if value, ok := values[field]; ok {
			image[key] = value
			delete(values, field)
		}
	}
	for field, key := range accountFields {
		if value, ok := values[field]; ok {
			account[key] = value
			delete(values, field)
		}
	}
	if value, ok := values["image_storage"]; ok {
		if storage, ok := value.(map[string]any); ok {
			previous, _ := image["storage"].(map[string]any)
			if storage["webdav_password"] == nil || storage["webdav_password"] == "" {
				storage["webdav_password"] = previous["webdav_password"]
			}
			delete(storage, "has_webdav_password")
		}
		image["storage"] = value
		delete(values, "image_storage")
	}
	if value, ok := values["image_upscale"]; ok {
		if upscale, ok := value.(map[string]any); ok {
			previous, _ := image["upscale"].(map[string]any)
			if upscale["http_api_key"] == nil || upscale["http_api_key"] == "" {
				if upscale["has_http_api_key"] == true && previous != nil {
					upscale["http_api_key"] = previous["http_api_key"]
				}
			}
			delete(upscale, "has_http_api_key")
		}
		image["upscale"] = value
		delete(values, "image_upscale")
	}
	c.raw["image"], c.raw["account"] = image, account
	for key, value := range values {
		if key != "api-key" {
			switch key {
			case "proxy_runtime":
				value = preserveClearance(c.raw[key], value)
			case "security":
				value = preserveSecurity(c.raw[key], value)
			case "backup":
				value = preserveBackup(c.raw[key], value)
			case "auth_service":
				value = preserveAuthService(c.raw[key], value)
			case "model_catalog":
				if mc, ok := value.(map[string]any); ok {
					mc["configured"] = true
					value = mc
				}
			}
			c.raw[key] = value
		}
	}
	data, err := yaml.Marshal(c.raw)
	if err != nil {
		return nil, err
	}
	if c.path != "" {
		if err := os.WriteFile(c.path, data, 0600); err != nil {
			return nil, err
		}
	}
	current := Config{
		DefaultModel: "auto", ThinkingEffort: "auto",
		ModelCatalog: DefaultModelCatalogSettings(),
		ProxyPool:    DefaultProxyPoolSettings(),
		AuthService:  DefaultAuthServiceSettings(),
		Image: ImageSettings{
			RetentionDays: 30, CleanupProtectGallery: true, CleanupProtectUserImages: true,
			PollTimeoutSeconds: 300, PollIntervalSeconds: 5, PollInitialWaitSeconds: 10,
			AccountConcurrency: 3, AccountRetries: 2, MaxConcurrency: 1000, PreflightQuotaCheck: false,
			CodexModel: "gpt-6-luna", CodexImageModel: defaultImageModelName, MinFreeMB: 500,
			Storage: ImageStorage{Mode: "local", WebDAVRootPath: "chatgpt2api/images"},
			Upscale: UpscaleSettings{Engine: "auto", FallbackBuiltin: true, TimeoutSeconds: 120, CLIModel: "realesrgan-x4plus", BuiltinSharpen: 0.65, MaxConcurrency: 0},
		},
		Backup: BackupSettings{
			Provider: "cloudflare_r2", Prefix: "backups", IntervalMinutes: 360, RotationKeep: 10,
			Include: BackupIncludeSettings{Config: true, Accounts: true, APIKeys: true, Conversations: true, Gallery: true, CDKs: true},
		},
	}
	if err := yaml.Unmarshal(data, &current); err != nil {
		return nil, err
	}
	c.Proxy, c.BaseURL, c.SystemPrompt, c.DefaultModel, c.ThinkingEffort, c.ModelCatalog, c.Account, c.Image, c.ProxyRuntime, c.ProxyPool, c.AuthService, c.Cache, c.Security, c.Backup = current.Proxy, current.BaseURL, current.SystemPrompt, current.DefaultModel, current.ThinkingEffort, normalizeModelCatalog(current.ModelCatalog), current.Account, current.Image, current.ProxyRuntime, normalizeProxyPool(current.ProxyPool), normalizeAuthService(current.AuthService), current.Cache, current.Security, current.Backup
	c.ImageModelName = current.ImageModelName
	if current.MaxUploadMB > 0 {
		c.MaxUploadMB = current.MaxUploadMB
	}
	if c.ImageModelName == "" {
		c.ImageModelName = defaultImageModelName
	}
	return c.publicLocked(), nil
}

func (c *Config) publicLocked() map[string]any {
	result := publicCopy(c.raw)
	delete(result, "image")
	delete(result, "account")
	result["image_model_name"] = c.ImageModelName
	result["image_retention_days"] = c.Image.RetentionDays
	result["cleanup_protect_gallery"] = c.Image.CleanupProtectGallery
	result["cleanup_protect_user_images"] = c.Image.CleanupProtectUserImages
	result["image_poll_timeout_secs"] = c.Image.PollTimeoutSeconds
	result["image_poll_interval_secs"] = c.Image.PollIntervalSeconds
	result["image_poll_initial_wait_secs"] = c.Image.PollInitialWaitSeconds
	result["image_account_concurrency"] = c.Image.AccountConcurrency
	result["image_account_retries"] = c.Image.AccountRetries
	result["image_max_concurrency"] = c.Image.MaxConcurrency
	result["image_preflight_quota_check"] = c.Image.PreflightQuotaCheck
	result["image_codex_model"] = c.Image.CodexModel
	result["image_codex_image_model"] = c.Image.CodexImageModel
	result["image_min_free_mb"] = c.Image.MinFreeMB
	result["refresh_account_interval_minute"] = c.Account.RefreshIntervalMinute
	result["auto_remove_invalid_accounts"] = c.Account.AutoRemoveInvalid
	result["auto_remove_rate_limited_accounts"] = c.Account.AutoRemoveRateLimited
	result["remove_conversation_after_result"] = c.Account.RemoveConversation
	storage := map[string]any{}
	data, _ := yaml.Marshal(c.Image.Storage)
	yaml.Unmarshal(data, &storage)
	storage["has_webdav_password"] = c.Image.Storage.WebDAVPassword != ""
	delete(storage, "webdav_password")
	result["image_storage"] = storage
	upscale := map[string]any{}
	upData, _ := yaml.Marshal(c.Image.Upscale)
	yaml.Unmarshal(upData, &upscale)
	upscale["has_http_api_key"] = c.Image.Upscale.HTTPAPIKey != ""
	delete(upscale, "http_api_key")
	result["image_upscale"] = upscale
	security := map[string]any{}
	secData, _ := yaml.Marshal(c.Security)
	yaml.Unmarshal(secData, &security)
	if review, ok := security["ai_review"].(map[string]any); ok {
		review["has_api_key"] = c.Security.AIReview.APIKey != ""
		delete(review, "api_key")
	}
	if security["sensitive_words"] == nil {
		security["sensitive_words"] = []string{}
	}
	result["security"] = security
	backup := map[string]any{}
	bakData, _ := yaml.Marshal(c.Backup)
	yaml.Unmarshal(bakData, &backup)
	backup["has_secret_access_key"] = c.Backup.SecretAccessKey != ""
	backup["has_passphrase"] = c.Backup.Passphrase != ""
	delete(backup, "secret_access_key")
	delete(backup, "passphrase")
	result["backup"] = backup
	modelCatalog := map[string]any{}
	mc := c.ModelCatalog
	if !mc.Configured && mc.RemoteURL == "" && mc.HashURL == "" && mc.SyncIntervalMinutes == 0 && len(mc.EnabledModels) == 0 && len(mc.CustomModels) == 0 && !mc.IncludeDated && !mc.StrictAllowlist {
		mc = DefaultModelCatalogSettings()
	}
	mc = normalizeModelCatalog(mc)
	mcData, _ := yaml.Marshal(mc)
	yaml.Unmarshal(mcData, &modelCatalog)
	if modelCatalog["enabled_models"] == nil {
		modelCatalog["enabled_models"] = []string{}
	}
	if modelCatalog["custom_models"] == nil {
		modelCatalog["custom_models"] = []CustomImageModel{}
	}
	result["model_catalog"] = modelCatalog
	proxyPool := map[string]any{}
	ppData, _ := yaml.Marshal(normalizeProxyPool(c.ProxyPool))
	yaml.Unmarshal(ppData, &proxyPool)
	result["proxy_pool"] = proxyPool
	authSvc := map[string]any{}
	as := normalizeAuthService(c.AuthService)
	asData, _ := yaml.Marshal(as)
	yaml.Unmarshal(asData, &authSvc)
	authSvc["has_service_token"] = as.ServiceToken != ""
	delete(authSvc, "service_token")
	result["auth_service"] = authSvc
	maskSecrets(result)
	return result
}
func publicCopy(values map[string]any) map[string]any {
	data, _ := yaml.Marshal(values)
	result := map[string]any{}
	yaml.Unmarshal(data, &result)
	delete(result, "api-key")
	return result
}
func maskSecrets(values map[string]any) {
	if runtime, ok := values["proxy_runtime"].(map[string]any); ok {
		if clearance, ok := runtime["clearance"].(map[string]any); ok {
			cookies, _ := clearance["cf_cookies"].(string)
			token, _ := clearance["cf_clearance"].(string)
			clearance["has_cf_cookies"] = cookies != ""
			clearance["has_cf_clearance"] = token != ""
			delete(clearance, "cf_cookies")
			delete(clearance, "cf_clearance")
		}
	}
}
func preserveClearance(current any, incoming any) any {
	next, ok := incoming.(map[string]any)
	if !ok {
		return incoming
	}
	previous, _ := current.(map[string]any)
	previousClearance, _ := previous["clearance"].(map[string]any)
	clearance, _ := next["clearance"].(map[string]any)
	if clearance == nil {
		return incoming
	}
	if clearance["has_cf_cookies"] == true && clearance["cf_cookies"] == nil {
		clearance["cf_cookies"] = previousClearance["cf_cookies"]
	}
	if clearance["has_cf_clearance"] == true && clearance["cf_clearance"] == nil {
		clearance["cf_clearance"] = previousClearance["cf_clearance"]
	}
	delete(clearance, "has_cf_cookies")
	delete(clearance, "has_cf_clearance")
	return next
}

func preserveSecurity(current any, incoming any) any {
	next, ok := incoming.(map[string]any)
	if !ok {
		return incoming
	}
	previous, _ := current.(map[string]any)
	prevReview, _ := previous["ai_review"].(map[string]any)
	review, _ := next["ai_review"].(map[string]any)
	if review != nil {
		if (review["api_key"] == nil || review["api_key"] == "") && review["has_api_key"] == true && prevReview != nil {
			review["api_key"] = prevReview["api_key"]
		}
		delete(review, "has_api_key")
	}
	return next
}

func preserveBackup(current any, incoming any) any {
	next, ok := incoming.(map[string]any)
	if !ok {
		return incoming
	}
	previous, _ := current.(map[string]any)
	if (next["secret_access_key"] == nil || next["secret_access_key"] == "") && next["has_secret_access_key"] == true && previous != nil {
		next["secret_access_key"] = previous["secret_access_key"]
	}
	if (next["passphrase"] == nil || next["passphrase"] == "") && next["has_passphrase"] == true && previous != nil {
		next["passphrase"] = previous["passphrase"]
	}
	delete(next, "has_secret_access_key")
	delete(next, "has_passphrase")
	return next
}

func preserveAuthService(current any, incoming any) any {
	next, ok := incoming.(map[string]any)
	if !ok {
		return incoming
	}
	previous, _ := current.(map[string]any)
	if (next["service_token"] == nil || next["service_token"] == "") && next["has_service_token"] == true && previous != nil {
		next["service_token"] = previous["service_token"]
	}
	delete(next, "has_service_token")
	return next
}

