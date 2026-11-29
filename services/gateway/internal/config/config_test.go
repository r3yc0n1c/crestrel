package config

import "testing"

func TestLoadFromEnvDerivesURLsFromBaseVars(t *testing.T) {
	t.Setenv("CRESTREL_DATABASE_URL", "")
	t.Setenv("CRESTREL_REDIS_ADDR", "")
	t.Setenv("CRESTREL_GATEWAY_ADDR", "")
	t.Setenv("CRESTREL_UPSTREAM_URL", "")
	t.Setenv("CRESTREL_POSTGRES_USER", "u1")
	t.Setenv("CRESTREL_POSTGRES_PASSWORD", "p1")
	t.Setenv("CRESTREL_POSTGRES_HOST", "pg.local")
	t.Setenv("CRESTREL_POSTGRES_PORT", "5544")
	t.Setenv("CRESTREL_POSTGRES_DB", "db1")
	t.Setenv("CRESTREL_REDIS_HOST", "rd.local")
	t.Setenv("CRESTREL_REDIS_PORT", "6677")
	t.Setenv("CRESTREL_GATEWAY_PORT", "9090")
	t.Setenv("CRESTREL_LLAMA_PORT", "9091")

	cfg := LoadFromEnv()
	if cfg.ListenAddr != ":9090" {
		t.Fatalf("expected :9090, got %s", cfg.ListenAddr)
	}
	if cfg.DatabaseURL != "postgres://u1:p1@pg.local:5544/db1?sslmode=disable" {
		t.Fatalf("unexpected DatabaseURL: %s", cfg.DatabaseURL)
	}
	if cfg.RedisAddr != "rd.local:6677" {
		t.Fatalf("unexpected RedisAddr: %s", cfg.RedisAddr)
	}
	if cfg.UpstreamURL != "http://127.0.0.1:9091" {
		t.Fatalf("unexpected UpstreamURL: %s", cfg.UpstreamURL)
	}
}
