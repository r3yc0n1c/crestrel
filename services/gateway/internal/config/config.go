package config

import (
	"fmt"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config holds runtime environment configuration for the Go gateway.
type Config struct {
	ListenAddr           string
	DatabaseURL          string
	RedisAddr            string
	UpstreamURL          string
	FallbackURL          string
	UpstreamAPIKey       string
	PolicyPath           string
	HITLHMACSecret       string
	DevReturnResumeToken bool
	AdminToken           string
	PIIMode              string
	ORTLibPath           string
	EmbedModelDir        string
	NERModelDir          string
	CORSOrigins          string
	AsyncAudit           bool
}

// Policy represents declarative YAML rules loaded from deploy/policies/default.yaml.
type Policy struct {
	Version      int                `yaml:"version" json:"version"`
	PII          PIIPolicy          `yaml:"pii" json:"pii"`
	Budgets      BudgetPolicy       `yaml:"budgets" json:"budgets"`
	Cache        CachePolicy        `yaml:"cache" json:"cache"`
	Fallback     FallbackPolicy     `yaml:"fallback" json:"fallback"`
	HITL         HITLPolicy         `yaml:"hitl" json:"hitl"`
	Capabilities CapabilitiesPolicy `yaml:"capabilities" json:"capabilities"`
}

type PIIPolicy struct {
	Mode         string   `yaml:"mode" json:"mode"`
	NERThreshold float32  `yaml:"ner_threshold" json:"ner_threshold"`
	Entities     []string `yaml:"entities" json:"entities"`
}

type BudgetPolicy struct {
	DefaultTPM            int64 `yaml:"default_tpm" json:"default_tpm"`
	DefaultBurst          int64 `yaml:"default_burst" json:"default_burst"`
	DailyCostMicros       int64 `yaml:"daily_cost_micros" json:"daily_cost_micros"`
	CostPer1kInputMicros  int64 `yaml:"cost_per_1k_input_micros" json:"cost_per_1k_input_micros"`
	CostPer1kOutputMicros int64 `yaml:"cost_per_1k_output_micros" json:"cost_per_1k_output_micros"`
	FailOpen              bool  `yaml:"fail_open" json:"fail_open"`
}

type CachePolicy struct {
	Enabled             bool    `yaml:"enabled" json:"enabled"`
	SimilarityThreshold float64 `yaml:"similarity_threshold" json:"similarity_threshold"`
	TTLSeconds          int     `yaml:"ttl_seconds" json:"ttl_seconds"`
	MaxTemperature      float64 `yaml:"max_temperature" json:"max_temperature"`
	L1MaxEntries        int     `yaml:"l1_max_entries" json:"l1_max_entries"`
}

type FallbackPolicy struct {
	TimeoutMs          int  `yaml:"timeout_ms" json:"timeout_ms"`
	RetryOn5xx         bool `yaml:"retry_on_5xx" json:"retry_on_5xx"`
	RetryOnInvalidJSON bool `yaml:"retry_on_invalid_json" json:"retry_on_invalid_json"`
}

func (f FallbackPolicy) Timeout() time.Duration {
	if f.TimeoutMs <= 0 {
		return 8 * time.Second
	}
	return time.Duration(f.TimeoutMs) * time.Millisecond
}

type HITLPolicy struct {
	WebhookURL         string `yaml:"webhook_url" json:"webhook_url"`
	ApprovalTTLSeconds int    `yaml:"approval_ttl_seconds" json:"approval_ttl_seconds"`
}

type CapabilitiesPolicy struct {
	DefaultEffect string           `yaml:"default_effect" json:"default_effect"`
	Rules         []CapabilityRule `yaml:"rules" json:"rules"`
}

type CapabilityRule struct {
	Tool        string            `yaml:"tool" json:"tool"`
	Tier        string            `yaml:"tier" json:"tier"`
	Effect      string            `yaml:"effect" json:"effect"`
	ArgPatterns map[string]string `yaml:"arg_patterns,omitempty" json:"arg_patterns,omitempty"`
}

// LoadFromEnv loads Config from process environment variables (pure 12-factor).
func LoadFromEnv() Config {
	gwAddr := envOr("CRESTREL_GATEWAY_ADDR", ":"+envOr("CRESTREL_GATEWAY_PORT", "8080"))
	dbURL := envOr("CRESTREL_DATABASE_URL", fmt.Sprintf(
		"postgres://%s:%s@%s:%s/%s?sslmode=disable",
		envOr("CRESTREL_POSTGRES_USER", "crestrel"),
		envOr("CRESTREL_POSTGRES_PASSWORD", "crestrel_dev"),
		envOr("CRESTREL_POSTGRES_HOST", "127.0.0.1"),
		envOr("CRESTREL_POSTGRES_PORT", "5435"),
		envOr("CRESTREL_POSTGRES_DB", "crestrel"),
	))
	redisAddr := envOr("CRESTREL_REDIS_ADDR", envOr("CRESTREL_REDIS_HOST", "127.0.0.1")+":"+envOr("CRESTREL_REDIS_PORT", "6385"))
	upstreamURL := envOr("CRESTREL_UPSTREAM_URL", "http://127.0.0.1:"+envOr("CRESTREL_LLAMA_PORT", "8081"))

	return Config{
		ListenAddr:           gwAddr,
		DatabaseURL:          dbURL,
		RedisAddr:            redisAddr,
		UpstreamURL:          strings.TrimRight(upstreamURL, "/"),
		FallbackURL:          strings.TrimRight(os.Getenv("CRESTREL_FALLBACK_URL"), "/"),
		UpstreamAPIKey:       os.Getenv("CRESTREL_UPSTREAM_API_KEY"),
		PolicyPath:           envOr("CRESTREL_POLICY_PATH", "deploy/policies/default.yaml"),
		HITLHMACSecret:       envOr("CRESTREL_HITL_HMAC_SECRET", "crestrel-dev-hmac-secret-change-in-prod"),
		DevReturnResumeToken: os.Getenv("CRESTREL_DEV_RETURN_RESUME_TOKEN") == "true",
		AdminToken:           strings.TrimSpace(os.Getenv("CRESTREL_ADMIN_TOKEN")),
		PIIMode:              envOr("CRESTREL_PII_MODE", "hybrid"),
		ORTLibPath:           envOr("CRESTREL_ORT_LIB_PATH", "/usr/lib/x86_64-linux-gnu/libonnxruntime.so.1.23.2"),
		EmbedModelDir:        envOr("CRESTREL_EMBED_MODEL_DIR", "models/bge-small-en-v1.5"),
		NERModelDir:          envOr("CRESTREL_NER_MODEL_DIR", "models/distilbert-ner-onnx"),
		CORSOrigins:          envOr("CRESTREL_CORS_ORIGINS", "*"),
		AsyncAudit:           os.Getenv("CRESTREL_ASYNC_AUDIT") == "true",
	}
}

// LoadPolicy parses YAML policy file or returns defaults when path is empty.
func LoadPolicy(path string) (Policy, error) {
	if path == "" {
		return DefaultPolicy(), nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return Policy{}, fmt.Errorf("read policy %q: %w", path, err)
	}
	p := DefaultPolicy()
	if err := yaml.Unmarshal(raw, &p); err != nil {
		return Policy{}, fmt.Errorf("parse policy %q: %w", path, err)
	}
	return p, nil
}

// DefaultPolicy provides safe fallback policy defaults.
func DefaultPolicy() Policy {
	return Policy{
		Version: 1,
		PII: PIIPolicy{
			Mode:         "hybrid",
			NERThreshold: 0.80,
			Entities:     []string{"EMAIL", "PHONE", "SSN", "CREDIT_CARD", "API_KEY", "JWT", "PEM", "IPV4", "PER", "LOC"},
		},
		Budgets: BudgetPolicy{
			DefaultTPM:            5000000,
			DefaultBurst:          4000,
			DailyCostMicros:       50000000,
			CostPer1kInputMicros:  150,
			CostPer1kOutputMicros: 600,
		},
		Cache: CachePolicy{
			Enabled:             true,
			SimilarityThreshold: 0.93,
			TTLSeconds:          3600,
			MaxTemperature:      0.25,
			L1MaxEntries:        4096,
		},
		Fallback: FallbackPolicy{
			TimeoutMs:          8000,
			RetryOn5xx:         true,
			RetryOnInvalidJSON: true,
		},
		HITL: HITLPolicy{
			ApprovalTTLSeconds: 900,
		},
		Capabilities: CapabilitiesPolicy{
			DefaultEffect: "REQUIRE_APPROVAL",
		},
	}
}

func envOr(k, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return fallback
}
