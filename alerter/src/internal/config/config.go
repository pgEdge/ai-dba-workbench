/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
// Package config handles configuration for the alerter service.
package config

import (
	"errors"
	"fmt"
	"math"
	"os"

	"github.com/pgedge/ai-workbench/pkg/anomaly"
	"github.com/pgedge/ai-workbench/pkg/datastoreconfig"
	"github.com/pgedge/ai-workbench/pkg/fileutil"
	"github.com/pgedge/ai-workbench/pkg/llmsettings"
	"gopkg.in/yaml.v3"
)

// DefaultLLMMaxTokens is the default output-token budget for tier-3
// reasoning calls (llm.max_tokens).
//
// The previous hardcoded 500-token budget was sized for a classification
// verdict alone. Reasoning models served through an OpenAI-compatible
// endpoint (llama.cpp hosting Qwen3, DeepSeek-R1 distills, gpt-oss, and
// similar) charge their thinking tokens against the same budget, so 500
// tokens are routinely consumed in full by the thinking block and the
// model never emits the verdict. 4096 leaves several thousand tokens of
// thinking room ahead of the small JSON verdict, and matches the server's
// llm.max_tokens default so operators see one number across the estate.
const DefaultLLMMaxTokens = 4096

// Config holds all configuration options for the alerter
type Config struct {
	// Datastore connection settings
	Datastore datastoreconfig.DatastoreConfig `yaml:"datastore"`

	// Connection pool settings
	Pool PoolConfig `yaml:"pool"`

	// Threshold engine settings
	Threshold ThresholdConfig `yaml:"threshold"`

	// Anomaly detection settings
	Anomaly AnomalyConfig `yaml:"anomaly"`

	// Baseline calculation settings
	Baselines BaselineConfig `yaml:"baselines"`

	// Correlation settings
	Correlation CorrelationConfig `yaml:"correlation"`

	// LLM provider settings
	LLM LLMConfig `yaml:"llm"`

	// Notifications settings
	Notifications NotificationsConfig `yaml:"notifications"`
}

// PoolConfig holds connection pool settings
type PoolConfig struct {
	MaxConnections int `yaml:"max_connections"`
	MaxIdleSeconds int `yaml:"max_idle_seconds"`
}

// DefaultThresholdTriggerCount is the default number of consecutive
// breaching metric samples a threshold rule needs before it raises an
// alert (threshold.trigger_count).
const DefaultThresholdTriggerCount = 2

// DefaultThresholdClearCount is the default number of consecutive
// non-breaching metric samples an active threshold alert needs before
// it clears (threshold.clear_count).
const DefaultThresholdClearCount = 3

// ThresholdConfig holds threshold engine settings
type ThresholdConfig struct {
	EvaluationIntervalSeconds int `yaml:"evaluation_interval_seconds"`

	// TriggerCount is the number of consecutive metric samples that
	// must breach a rule's threshold before an alert is raised. Samples
	// are distinct collected_at values for one rule, connection and
	// database, not evaluation cycles, so re-reading a sample the probe
	// has not yet replaced does not advance the count. 1 raises on the
	// first breaching sample. Must be at least 1. See GitHub issue #614.
	TriggerCount int `yaml:"trigger_count"`

	// ClearCount is the number of consecutive metric samples that must
	// be within a rule's threshold before an active alert clears,
	// counted in the same way as TriggerCount. 1 clears on the first
	// such sample. Must be at least 1.
	ClearCount int `yaml:"clear_count"`
}

// AnomalyConfig holds anomaly detection settings
type AnomalyConfig struct {
	Enabled      bool               `yaml:"enabled"`
	Tier1        Tier1Config        `yaml:"tier1"`
	Tier2        Tier2Config        `yaml:"tier2"`
	Tier3        Tier3Config        `yaml:"tier3"`
	Reevaluation ReevaluationConfig `yaml:"reevaluation"`

	// ProviderHealth controls the system alert raised when the
	// embedding or reasoning provider keeps failing.
	ProviderHealth ProviderHealthConfig `yaml:"provider_health"`
}

// DefaultProviderFailureThreshold is the default number of consecutive
// failed calls to an LLM provider, from one tier, before the alerter
// raises a system alert about it.
const DefaultProviderFailureThreshold = 3

// DefaultProviderFailureRate is the default share of an LLM provider's
// recent calls, from one tier, that must fail for the alerter to raise
// the system alert about it whatever the consecutive count. See GitHub
// issue #593.
const DefaultProviderFailureRate = 0.3

// DefaultProviderFailureRateWindow is the default number of recent calls
// over which the failure rate is measured.
const DefaultProviderFailureRateWindow = 20

// MaxProviderFailureRateWindow bounds failure_rate_window, since the
// alerter keeps the outcome of that many calls for each tier and
// provider.
const MaxProviderFailureRateWindow = 1000

// ProviderHealthConfig holds the settings for the system alert the
// alerter raises when the Tier 2 embedding, Tier 3 classification or
// re-evaluation calls to an LLM provider keep failing. See GitHub issue
// #582.
type ProviderHealthConfig struct {
	// FailureThreshold is the number of consecutive failed calls from
	// one tier to one provider that opens the alert. The first
	// successful call clears it unless FailureRate keeps it open. A
	// failed startup health check opens
	// the alert at once, whatever the threshold. Must be at least 1.
	FailureThreshold int `yaml:"failure_threshold"`

	// FailureRate is the share of the last FailureRateWindow calls
	// from one tier to one provider that, once failed, opens the alert
	// even when the failures are not consecutive. The alert then stays
	// open until fewer than that share are failing. Must be greater
	// than 0 and at most 1.
	FailureRate float64 `yaml:"failure_rate"`

	// FailureRateWindow is the number of most recent calls the failure
	// rate is measured over. Must be between 1 and
	// MaxProviderFailureRateWindow.
	FailureRateWindow int `yaml:"failure_rate_window"`
}

// Tier1Config holds Tier 1 statistical detection settings
type Tier1Config struct {
	Enabled                   bool    `yaml:"enabled"`
	DefaultSensitivity        float64 `yaml:"default_sensitivity"`
	EvaluationIntervalSeconds int     `yaml:"evaluation_interval_seconds"`

	// MaxZScore clamps |z_score| to this value before the
	// sensitivity comparison. 0 disables the cap.
	MaxZScore float64 `yaml:"max_z_score"`

	// VarianceFloor applies a hybrid floor to the baseline
	// standard deviation before computing the z-score.
	VarianceFloor VarianceFloorConfig `yaml:"variance_floor"`

	// Warmup suppresses anomaly detection on baselines that
	// have not seen enough samples or wall-clock time to be
	// trustworthy.
	Warmup WarmupConfig `yaml:"warmup"`

	// ClearCount is the number of consecutive distinct samples of
	// an active anomaly alert's metric that must score back inside
	// the sensitivity band before the alert is cleared. Tier 1
	// passes that re-score a sample already counted do not add to
	// it. Must be at least 1. See GitHub issue #611.
	ClearCount int `yaml:"clear_count"`

	// MetricFloors overrides the built-in per-metric floors, keyed by
	// metric name; read the resolved floors with MetricFloor. See
	// metric_floors.go and GitHub issue #617.
	MetricFloors map[string]MetricFloorConfig `yaml:"metric_floors"`
}

// DefaultAnomalyClearCount is the default for anomaly.tier1.clear_count:
// an anomaly alert clears on its third consecutive in-band sample, which
// for a probe collecting every 300 seconds is about ten minutes after the
// first.
const DefaultAnomalyClearCount = 3

// VarianceFloorConfig parameterises the hybrid variance floor. It is
// the shared pkg/anomaly type, so the YAML keys and the scoring that
// reads them have one definition.
type VarianceFloorConfig = anomaly.VarianceFloorConfig

// WarmupConfig holds per-period_type warmup thresholds for tier-1
// anomaly detection; see anomaly.WarmupConfig.
type WarmupConfig = anomaly.WarmupConfig

// PerPeriodWarmupConfig gates a single period_type; see
// anomaly.PeriodWarmup.
type PerPeriodWarmupConfig = anomaly.PeriodWarmup

// Tier2Config holds Tier 2 embedding similarity settings
type Tier2Config struct {
	Enabled              bool    `yaml:"enabled"`
	SuppressionThreshold float64 `yaml:"suppression_threshold"`
	SimilarityThreshold  float64 `yaml:"similarity_threshold"`
}

// Tier3Config holds Tier 3 LLM classification settings
type Tier3Config struct {
	Enabled        bool `yaml:"enabled"`
	TimeoutSeconds int  `yaml:"timeout_seconds"`

	// DecisionSuppressThreshold applies when llm.decision_provider is
	// set. The decision model answers "is this anomaly a real issue
	// that requires attention?" with the probability of yes, and Tier 3
	// suppresses the candidate when the probability of no, one minus
	// that, is at least this value; otherwise it raises the alert.
	// Raising it suppresses fewer candidates. Must be greater than 0
	// and less than 1 whilst a decision provider is configured.
	// Default: DefaultDecisionSuppressThreshold. See GitHub issue #626.
	DecisionSuppressThreshold float64 `yaml:"decision_suppress_threshold"`
}

// DefaultDecisionSuppressThreshold is the default for
// anomaly.tier3.decision_suppress_threshold: a candidate is suppressed
// when the decision model thinks it more likely than not to be a false
// positive.
const DefaultDecisionSuppressThreshold = 0.5

// ReevaluationConfig holds re-evaluation settings for acknowledged anomaly alerts
type ReevaluationConfig struct {
	Enabled         bool `yaml:"enabled"`
	IntervalSeconds int  `yaml:"interval_seconds"`
	TimeoutSeconds  int  `yaml:"timeout_seconds"`
	MaxPerCycle     int  `yaml:"max_per_cycle"`
}

// BaselineConfig holds baseline calculation settings.
//
// LookbackDays bounds every baseline's earliest_sample_at: the
// historical queries only read samples inside the window, and the
// calculator overwrites earliest_sample_at on each refresh, so no
// baseline can ever report a span longer than the lookback. A warmup
// tier whose MinSpanHours exceeds LookbackDays*24 is therefore
// unreachable; see UnreachableWarmupPeriods. The default of 15 days
// gives every weekday at least two occurrences and clears the daily
// tier's default 336 hour span with a day to spare.
type BaselineConfig struct {
	RefreshIntervalSeconds int `yaml:"refresh_interval_seconds"`
	LookbackDays           int `yaml:"lookback_days"`
}

// DefaultLookbackDays is the lookback applied when
// baselines.lookback_days is unset or not positive.
const DefaultLookbackDays = 15

// EffectiveLookbackDays returns the lookback the baseline calculator
// uses, substituting DefaultLookbackDays for a non-positive setting.
func (c *Config) EffectiveLookbackDays() int {
	if c.Baselines.LookbackDays <= 0 {
		return DefaultLookbackDays
	}
	return c.Baselines.LookbackDays
}

// UnreachableWarmupPeriods lists the warmup period types ("all",
// "hourly", "daily") whose min_span_hours exceeds the lookback window
// in hours. A baseline row of such a type can never pass anomaly.IsWarm
// (pkg/anomaly) because its earliest_sample_at is never older than the lookback, so
// the selector silently falls through to the next tier. Callers log the
// result rather than rejecting the configuration, because the shipped
// example files once carried exactly this combination.
func (c *Config) UnreachableWarmupPeriods() []string {
	lookbackHours := c.EffectiveLookbackDays() * 24
	w := c.Anomaly.Tier1.Warmup
	tiers := []struct {
		name string
		cfg  PerPeriodWarmupConfig
	}{
		{"all", w.All},
		{"hourly", w.Hourly},
		{"daily", w.Daily},
	}
	var out []string
	for _, t := range tiers {
		if t.cfg.MinSpanHours > lookbackHours {
			out = append(out, t.name)
		}
	}
	return out
}

// CorrelationConfig holds correlation detection settings
type CorrelationConfig struct {
	WindowSeconds int `yaml:"window_seconds"`
}

// LLMConfig holds LLM provider settings
type LLMConfig struct {
	EmbeddingProvider string `yaml:"embedding_provider"`
	ReasoningProvider string `yaml:"reasoning_provider"`

	// DecisionProvider selects an optional decision model for Tier 3
	// classification: "typesafe" or "openai". Empty, "none" or
	// "disabled" leaves Tier 3 on the reasoning provider alone. When it
	// is set, Tier 3 asks the decision model first and falls back to
	// the reasoning provider for any candidate the decision model fails
	// to classify. Re-evaluation always uses the reasoning provider.
	// See GitHub issue #626.
	DecisionProvider string `yaml:"decision_provider"`

	// MaxTokens caps the output tokens of a tier-3 reasoning call.
	// Reasoning models charge their thinking blocks against this same
	// budget, so a small value leaves no room for the classification
	// verdict itself. A value of 0 or less selects
	// llm.DefaultReasoningMaxTokens. Default: 4096.
	MaxTokens int `yaml:"max_tokens"`

	// Temperature is the sampling temperature for reasoning calls:
	// unset sends DefaultLLMTemperature, a number is sent as-is (0
	// included), and "off" sends none, for models that reject one.
	Temperature TemperatureSetting `yaml:"temperature"`

	Ollama    OllamaConfig    `yaml:"ollama"`
	OpenAI    OpenAIConfig    `yaml:"openai"`
	Anthropic AnthropicConfig `yaml:"anthropic"`
	Voyage    VoyageConfig    `yaml:"voyage"`
	Gemini    GeminiConfig    `yaml:"gemini"`
	TypeSafe  TypeSafeConfig  `yaml:"typesafe"`
}

// DecisionProviderEnabled reports whether llm.decision_provider selects a
// decision provider rather than leaving it off.
func (l *LLMConfig) DecisionProviderEnabled() bool {
	switch l.DecisionProvider {
	case "", "none", "disabled":
		return false
	default:
		return true
	}
}

// NotificationsConfig holds notification settings
type NotificationsConfig struct {
	// Enabled enables/disables notifications
	Enabled bool `yaml:"enabled"`

	// SecretFile is the path to the file containing the encryption key
	// The file should contain a hex-encoded 32-byte key (64 hex characters)
	SecretFile string `yaml:"secret_file"`

	// ProcessIntervalSeconds is how often to process pending notifications
	// Default: 30
	ProcessIntervalSeconds int `yaml:"process_interval_seconds"`

	// ReminderCheckIntervalMinutes is how often to check for due reminders
	// Default: 60
	ReminderCheckIntervalMinutes int `yaml:"reminder_check_interval_minutes"`

	// MaxRetryAttempts is the maximum number of retry attempts for failed notifications
	// Default: 3
	MaxRetryAttempts int `yaml:"max_retry_attempts"`

	// RetryBackoffMinutes is the backoff schedule for retries (array of minutes)
	// Default: [5, 15, 60]
	RetryBackoffMinutes []int `yaml:"retry_backoff_minutes"`

	// HTTPTimeoutSeconds is the timeout for HTTP requests (webhooks, Slack, Mattermost)
	// Default: 30
	HTTPTimeoutSeconds int `yaml:"http_timeout_seconds"`

	// HTTPMaxIdleConns is the maximum number of idle HTTP connections
	// Default: 10
	HTTPMaxIdleConns int `yaml:"http_max_idle_conns"`

	// AllowInternalNetworks permits notification deliveries (webhook,
	// Slack, Mattermost, Telegram and SMTP) to private, loopback and
	// other internal addresses, such as a mail relay or a self-hosted
	// Mattermost on the local network. Unspecified, link-local and
	// cloud metadata addresses stay refused either way. The check is
	// made on every address the alerter actually connects to.
	// Default: false (internal addresses are refused)
	AllowInternalNetworks bool `yaml:"allow_internal_networks"`
}

// ResolveServerSecret loads the server secret used to decrypt
// notification channel credentials.
//
// Search order (highest priority first):
//
//  1. The explicit SecretFile path from the YAML config (if set).
//  2. The per-user config directory reported by os.UserConfigDir(),
//     under pgedge/ai-dba-alerter.secret.
//  3. The system-wide path /etc/pgedge/ai-dba-alerter.secret.
//
// This mirrors the precedence the collector and server apply via
// fileutil.GetDefaultConfigPath, so all three services resolve their
// default secret paths identically. The existing ReadSecretFile
// semantics (empty-file rejection, permissive-mode warning) are
// preserved for every candidate.
func (n *NotificationsConfig) ResolveServerSecret() (string, error) {
	// If a secret file is explicitly specified, use it directly.
	if n.SecretFile != "" {
		secret, err := fileutil.ReadSecretFile(n.SecretFile)
		if err != nil {
			return "", fmt.Errorf("failed to read secret file: %w", err)
		}
		return secret, nil
	}

	// Resolve via the shared helper so all three services apply
	// identical precedence to default paths.
	if path := fileutil.GetDefaultConfigPath("", "ai-dba-alerter.secret"); path != "" {
		secret, err := fileutil.ReadSecretFile(path)
		if err != nil {
			return "", fmt.Errorf("failed to read secret file %s: %w", path, err)
		}
		return secret, nil
	}

	return "", fmt.Errorf("server secret file not found. Searched: " +
		"per-user config dir (~/.config/pgedge or platform " +
		"equivalent) and /etc/pgedge/ai-dba-alerter.secret")
}

// OllamaConfig holds Ollama provider settings
type OllamaConfig struct {
	BaseURL        string `yaml:"base_url"`
	EmbeddingModel string `yaml:"embedding_model"`
	ReasoningModel string `yaml:"reasoning_model"`

	// RequestSettings holds reasoning_effort, prompt_caching and
	// extra_body, applied to the tier-3 reasoning client when this
	// provider is llm.reasoning_provider.
	RequestSettings llmsettings.Settings `yaml:",inline"`
}

// OpenAIConfig holds OpenAI provider settings
type OpenAIConfig struct {
	APIKeyFile     string `yaml:"api_key_file"`
	BaseURL        string `yaml:"base_url"`
	EmbeddingModel string `yaml:"embedding_model"`
	ReasoningModel string `yaml:"reasoning_model"`

	// DecisionModel is the model of OpenAI's Decisions API used when
	// llm.decision_provider is "openai".
	DecisionModel string `yaml:"decision_model"`
	apiKey        string

	// RequestSettings holds reasoning_effort, prompt_caching and
	// extra_body, applied to the tier-3 reasoning client when this
	// provider is llm.reasoning_provider.
	RequestSettings llmsettings.Settings `yaml:",inline"`
}

// AnthropicConfig holds Anthropic provider settings
type AnthropicConfig struct {
	APIKeyFile     string `yaml:"api_key_file"`
	BaseURL        string `yaml:"base_url"`
	ReasoningModel string `yaml:"reasoning_model"`
	apiKey         string

	// RequestSettings holds reasoning_effort, prompt_caching and
	// extra_body, applied to the tier-3 reasoning client when this
	// provider is llm.reasoning_provider.
	RequestSettings llmsettings.Settings `yaml:",inline"`
}

// VoyageConfig holds Voyage provider settings
type VoyageConfig struct {
	APIKeyFile     string `yaml:"api_key_file"`
	BaseURL        string `yaml:"base_url"`
	EmbeddingModel string `yaml:"embedding_model"`
	apiKey         string
}

// GeminiConfig holds Google Gemini provider settings
type GeminiConfig struct {
	APIKeyFile     string `yaml:"api_key_file"`
	BaseURL        string `yaml:"base_url"`
	EmbeddingModel string `yaml:"embedding_model"`
	ReasoningModel string `yaml:"reasoning_model"`
	apiKey         string

	// RequestSettings holds reasoning_effort, prompt_caching and
	// extra_body, applied to the tier-3 reasoning client when this
	// provider is llm.reasoning_provider.
	RequestSettings llmsettings.Settings `yaml:",inline"`
}

// TypeSafeConfig holds the settings of the TypeSafe provider, which serves
// the Jev decision models and is used only as llm.decision_provider.
type TypeSafeConfig struct {
	APIKeyFile    string `yaml:"api_key_file"`
	BaseURL       string `yaml:"base_url"`
	DecisionModel string `yaml:"decision_model"`
	apiKey        string
}

// NewConfig creates a new Config with default values
func NewConfig() *Config {
	return &Config{
		Datastore: datastoreconfig.DatastoreConfig{
			Host:     "localhost",
			Database: "ai_workbench",
			Username: "postgres",
			Port:     5432,
			SSLMode:  "prefer",
		},
		Pool: PoolConfig{
			MaxConnections: 10,
			MaxIdleSeconds: 300,
		},
		Threshold: ThresholdConfig{
			EvaluationIntervalSeconds: 60,
			TriggerCount:              DefaultThresholdTriggerCount,
			ClearCount:                DefaultThresholdClearCount,
		},
		Anomaly: AnomalyConfig{
			Enabled: true,
			Tier1: Tier1Config{
				Enabled:                   true,
				DefaultSensitivity:        3.0,
				EvaluationIntervalSeconds: 60,
				MaxZScore:                 100.0,
				ClearCount:                DefaultAnomalyClearCount,
				VarianceFloor: VarianceFloorConfig{
					RelativePct:   0.05,
					AbsoluteFloor: 0.001,
				},
				Warmup: WarmupConfig{
					All: PerPeriodWarmupConfig{
						MinSamples:   100,
						MinSpanHours: 24,
					},
					Hourly: PerPeriodWarmupConfig{
						MinSamples:   5,
						MinSpanHours: 120,
					},
					Daily: PerPeriodWarmupConfig{
						MinSamples:   3,
						MinSpanHours: 336,
					},
				},
			},
			Tier2: Tier2Config{
				Enabled:              true,
				SuppressionThreshold: 0.85,
				SimilarityThreshold:  0.3,
			},
			Tier3: Tier3Config{
				Enabled:                   true,
				TimeoutSeconds:            30,
				DecisionSuppressThreshold: DefaultDecisionSuppressThreshold,
			},
			Reevaluation: ReevaluationConfig{
				Enabled:         true,
				IntervalSeconds: 300,
				TimeoutSeconds:  30,
				MaxPerCycle:     10,
			},
			ProviderHealth: ProviderHealthConfig{
				FailureThreshold:  DefaultProviderFailureThreshold,
				FailureRate:       DefaultProviderFailureRate,
				FailureRateWindow: DefaultProviderFailureRateWindow,
			},
		},
		Baselines: BaselineConfig{
			RefreshIntervalSeconds: 3600,
			LookbackDays:           DefaultLookbackDays,
		},
		Correlation: CorrelationConfig{
			WindowSeconds: 120,
		},
		LLM: LLMConfig{
			EmbeddingProvider: "ollama",
			ReasoningProvider: "ollama",
			MaxTokens:         DefaultLLMMaxTokens,
			Ollama: OllamaConfig{
				BaseURL:        "http://localhost:11434",
				EmbeddingModel: "nomic-embed-text",
				ReasoningModel: "qwen2.5:7b-instruct",
			},
			OpenAI: OpenAIConfig{
				EmbeddingModel: "text-embedding-3-small",
				ReasoningModel: "gpt-6-luna",
				DecisionModel:  "gpt-6-luna",
			},
			Anthropic: AnthropicConfig{
				ReasoningModel: "claude-haiku-4-5",
			},
			Voyage: VoyageConfig{
				EmbeddingModel: "voyage-3-lite",
			},
			Gemini: GeminiConfig{
				EmbeddingModel: "gemini-embedding-001",
				ReasoningModel: "gemini-3.8-flash",
			},
			TypeSafe: TypeSafeConfig{
				DecisionModel: "jev-latest",
			},
		},
	}
}

// LoadFromFile loads configuration from a YAML file
func (c *Config) LoadFromFile(filename string) error {
	data, err := os.ReadFile(filename) // #nosec G304 - Config file path is provided by administrator
	if err != nil {
		return fmt.Errorf("failed to read config file: %w", err)
	}

	if err := yaml.Unmarshal(data, c); err != nil {
		return fmt.Errorf("failed to parse YAML config: %w", err)
	}

	// Apply defaults for notification and LLM settings
	c.SetNotificationDefaults()
	c.SetLLMDefaults()

	return nil
}

// LoadPassword loads the password from password file if specified
func (c *Config) LoadPassword() error {
	if c.Datastore.Password != "" {
		return nil
	}

	if c.Datastore.PasswordFile != "" {
		password, err := fileutil.ReadSecretFile(c.Datastore.PasswordFile)
		if err != nil {
			return fmt.Errorf("failed to read password file: %w", err)
		}
		c.Datastore.Password = password
	}

	return nil
}

// LoadAPIKeys loads API keys from their respective files. It attempts
// every configured key file, so that one unreadable file does not leave
// the other providers without their keys, keeps each key it reads, and
// returns the failures joined with errors.Join, or nil when there are
// none.
func (c *Config) LoadAPIKeys() error {
	keys := []struct {
		provider string
		file     string
		key      *string
	}{
		{"OpenAI", c.LLM.OpenAI.APIKeyFile, &c.LLM.OpenAI.apiKey},
		{"Anthropic", c.LLM.Anthropic.APIKeyFile, &c.LLM.Anthropic.apiKey},
		{"Voyage", c.LLM.Voyage.APIKeyFile, &c.LLM.Voyage.apiKey},
		{"Gemini", c.LLM.Gemini.APIKeyFile, &c.LLM.Gemini.apiKey},
		{"TypeSafe", c.LLM.TypeSafe.APIKeyFile, &c.LLM.TypeSafe.apiKey},
	}
	var errs []error
	for _, k := range keys {
		if k.file == "" {
			continue
		}
		key, err := fileutil.ReadSecretFile(k.file)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to read %s API key: %w", k.provider, err))
			continue
		}
		*k.key = key
	}
	return errors.Join(errs...)
}

// GetOpenAIAPIKey returns the loaded OpenAI API key
func (c *Config) GetOpenAIAPIKey() string {
	return c.LLM.OpenAI.apiKey
}

// GetAnthropicAPIKey returns the loaded Anthropic API key
func (c *Config) GetAnthropicAPIKey() string {
	return c.LLM.Anthropic.apiKey
}

// GetVoyageAPIKey returns the loaded Voyage API key
func (c *Config) GetVoyageAPIKey() string {
	return c.LLM.Voyage.apiKey
}

// GetGeminiAPIKey returns the loaded Gemini API key
func (c *Config) GetGeminiAPIKey() string {
	return c.LLM.Gemini.apiKey
}

// GetTypeSafeAPIKey returns the loaded TypeSafe API key
func (c *Config) GetTypeSafeAPIKey() string {
	return c.LLM.TypeSafe.apiKey
}

// Validate checks if the configuration is valid
func (c *Config) Validate() error {
	if c.Datastore.Host == "" {
		return fmt.Errorf("datastore.host is required")
	}
	if c.Datastore.Database == "" {
		return fmt.Errorf("datastore.database is required")
	}
	if c.Datastore.Username == "" {
		return fmt.Errorf("datastore.username is required")
	}
	if c.Datastore.Port <= 0 || c.Datastore.Port > 65535 {
		return fmt.Errorf("datastore.port must be between 1 and 65535")
	}
	if c.Pool.MaxConnections <= 0 {
		return fmt.Errorf("pool.max_connections must be greater than 0")
	}
	if c.Threshold.TriggerCount < 1 {
		return fmt.Errorf("threshold.trigger_count must be at least 1")
	}
	if c.Threshold.ClearCount < 1 {
		return fmt.Errorf("threshold.clear_count must be at least 1")
	}
	if c.Anomaly.Tier1.MaxZScore < 0 ||
		math.IsNaN(c.Anomaly.Tier1.MaxZScore) ||
		math.IsInf(c.Anomaly.Tier1.MaxZScore, 0) {
		return fmt.Errorf(
			"anomaly.tier1.max_z_score must be a finite non-negative number")
	}
	if c.Anomaly.Tier1.VarianceFloor.RelativePct < 0 ||
		math.IsNaN(c.Anomaly.Tier1.VarianceFloor.RelativePct) ||
		math.IsInf(c.Anomaly.Tier1.VarianceFloor.RelativePct, 0) {
		return fmt.Errorf(
			"anomaly.tier1.variance_floor.relative_pct must be a finite non-negative number")
	}
	if c.Anomaly.Tier1.VarianceFloor.AbsoluteFloor < 0 ||
		math.IsNaN(c.Anomaly.Tier1.VarianceFloor.AbsoluteFloor) ||
		math.IsInf(c.Anomaly.Tier1.VarianceFloor.AbsoluteFloor, 0) {
		return fmt.Errorf(
			"anomaly.tier1.variance_floor.absolute_floor must be a finite non-negative number")
	}
	if c.Anomaly.Tier1.Warmup.All.MinSamples < 0 ||
		c.Anomaly.Tier1.Warmup.All.MinSpanHours < 0 ||
		c.Anomaly.Tier1.Warmup.Hourly.MinSamples < 0 ||
		c.Anomaly.Tier1.Warmup.Hourly.MinSpanHours < 0 ||
		c.Anomaly.Tier1.Warmup.Daily.MinSamples < 0 ||
		c.Anomaly.Tier1.Warmup.Daily.MinSpanHours < 0 {
		return fmt.Errorf("anomaly.tier1.warmup thresholds must be >= 0")
	}
	if c.Anomaly.Tier1.ClearCount < 1 {
		return fmt.Errorf("anomaly.tier1.clear_count must be at least 1")
	}
	if err := validateMetricFloors(c.Anomaly.Tier1.MetricFloors); err != nil {
		return err
	}
	if c.Anomaly.ProviderHealth.FailureThreshold < 1 {
		return fmt.Errorf("anomaly.provider_health.failure_threshold must be at least 1")
	}
	if rate := c.Anomaly.ProviderHealth.FailureRate; math.IsNaN(rate) || rate <= 0 || rate > 1 {
		return fmt.Errorf("anomaly.provider_health.failure_rate must be greater than 0 and at most 1")
	}
	if window := c.Anomaly.ProviderHealth.FailureRateWindow; window < 1 ||
		window > MaxProviderFailureRateWindow {
		return fmt.Errorf("anomaly.provider_health.failure_rate_window must be between 1 and %d",
			MaxProviderFailureRateWindow)
	}
	if err := c.LLM.Temperature.validate(c.LLM.ReasoningProvider); err != nil {
		return err
	}
	if err := c.validateRequestSettings(); err != nil {
		return err
	}
	return c.validateDecisionProvider()
}

// validateRequestSettings checks the reasoning_effort, prompt_caching and
// extra_body settings of every provider section, whether or not that
// provider is in use, so a mistake is caught before it is switched on.
func (c *Config) validateRequestSettings() error {
	sections := []struct {
		name     string
		settings llmsettings.Settings
	}{
		{"llm.openai", c.LLM.OpenAI.RequestSettings},
		{"llm.anthropic", c.LLM.Anthropic.RequestSettings},
		{"llm.gemini", c.LLM.Gemini.RequestSettings},
		{"llm.ollama", c.LLM.Ollama.RequestSettings},
	}
	for _, s := range sections {
		if err := s.settings.Validate(s.name); err != nil {
			return err
		}
	}
	return nil
}

// validateDecisionProvider checks llm.decision_provider and, when one is
// selected, anomaly.tier3.decision_suppress_threshold.
func (c *Config) validateDecisionProvider() error {
	switch c.LLM.DecisionProvider {
	case "", "none", "disabled":
		return nil
	case "typesafe", "openai":
	default:
		return fmt.Errorf("llm.decision_provider must be typesafe, openai, none, disabled or empty, not %q",
			c.LLM.DecisionProvider)
	}
	if t := c.Anomaly.Tier3.DecisionSuppressThreshold; math.IsNaN(t) || t <= 0 || t >= 1 {
		return fmt.Errorf("anomaly.tier3.decision_suppress_threshold must be greater than 0 and less than 1")
	}
	return nil
}

// GetDefaultConfigPath returns the path to an existing default
// alerter config file, or "" if none was found. Searches the
// per-user config directory (e.g. ~/.config/pgedge/) first, then
// /etc/pgedge/. The binaryPath parameter is no longer consulted
// but kept for caller stability.
func GetDefaultConfigPath(binaryPath string) string {
	return fileutil.GetDefaultConfigPath(binaryPath, "ai-dba-alerter.yaml")
}

// ConfigFileExists checks if a config file exists at the given path
func ConfigFileExists(path string) bool {
	return fileutil.FileExists(path)
}

// SetLLMDefaults sets default values for LLM config that a YAML file may
// have left unset. NewConfig already seeds these defaults, but a caller
// that loads into a bare Config (or a YAML file that sets llm.max_tokens
// to 0) must still end up with a usable budget.
func (c *Config) SetLLMDefaults() {
	if c.LLM.MaxTokens <= 0 {
		c.LLM.MaxTokens = DefaultLLMMaxTokens
	}
}

// SetNotificationDefaults sets default values for notification config
func (c *Config) SetNotificationDefaults() {
	if c.Notifications.ProcessIntervalSeconds == 0 {
		c.Notifications.ProcessIntervalSeconds = 30
	}
	if c.Notifications.ReminderCheckIntervalMinutes == 0 {
		c.Notifications.ReminderCheckIntervalMinutes = 60
	}
	if c.Notifications.MaxRetryAttempts == 0 {
		c.Notifications.MaxRetryAttempts = 3
	}
	if len(c.Notifications.RetryBackoffMinutes) == 0 {
		c.Notifications.RetryBackoffMinutes = []int{5, 15, 60}
	}
	if c.Notifications.HTTPTimeoutSeconds == 0 {
		c.Notifications.HTTPTimeoutSeconds = 30
	}
	if c.Notifications.HTTPMaxIdleConns == 0 {
		c.Notifications.HTTPMaxIdleConns = 10
	}
}
