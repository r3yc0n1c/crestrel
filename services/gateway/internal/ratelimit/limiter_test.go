package ratelimit

import (
	"context"
	"testing"
	"time"

	"github.com/crestrel/crestrel/services/gateway/internal/config"
)

func TestLuaTokenBucketAndDailyBudget(t *testing.T) {
	addr := config.LoadFromEnv().RedisAddr
	pol := config.BudgetPolicy{
		DefaultTPM:           600, // 10/sec
		DefaultBurst:         20,
		DailyCostMicros:      150,
		CostPer1kInputMicros: 5000, // 5 micros per token -> 12 tokens = 60 micros
	}
	lim, err := NewLimiter(addr, pol)
	if err != nil {
		t.Skipf("redis unavailable for integration test: %v", err)
	}
	defer lim.Close()

	tenant := "test-tenant-" + time.Now().Format("150405.000")
	ctx := context.Background()
	defer func() {
		day := time.Now().UTC().Format("2006-01-02")
		_ = lim.rdb.Del(ctx, "crestrel:rl:"+tenant, "crestrel:budget:"+tenant+":"+day)
	}()

	d1, err := lim.Allow(ctx, tenant, 12)
	if err != nil || !d1.Allowed {
		t.Fatalf("expected first request allowed, got %+v err=%v", d1, err)
	}
	if d1.Remaining != 8 {
		t.Fatalf("expected 8 remaining tokens, got %d", d1.Remaining)
	}

	// Exhaust remaining 8 tokens immediately.
	d2, err := lim.Allow(ctx, tenant, 12)
	if err != nil {
		t.Fatalf("second Allow error: %v", err)
	}
	if d2.Allowed || d2.Reason != "rate_limited" || d2.RetryMs <= 0 {
		t.Fatalf("expected rate_limited rejection, got %+v", d2)
	}

	// Single request larger than DefaultBurst must NOT raise burst capacity dynamically (25 * 5 = 125 <= 150 budget, > 20 burst).
	dBurst, err := lim.Allow(ctx, tenant+"-oversize", 25)
	if err != nil {
		t.Fatalf("oversize Allow error: %v", err)
	}
	if dBurst.Allowed || dBurst.Reason != "rate_limited" {
		t.Fatalf("expected oversize prompt > DefaultBurst to be rejected, got %+v", dBurst)
	}

	// Exceed daily budget ceiling on a fresh bucket.
	polBudget := pol
	polBudget.DefaultBurst = 100
	polBudget.DailyCostMicros = 100
	limBudget, _ := NewLimiter(addr, polBudget)
	defer limBudget.Close()
	tenantBudget := tenant + "-budget"
	defer func() {
		day := time.Now().UTC().Format("2006-01-02")
		_ = lim.rdb.Del(ctx, "crestrel:rl:"+tenantBudget, "crestrel:budget:"+tenantBudget+":"+day)
	}()
	_, _ = limBudget.Allow(ctx, tenantBudget, 15)     // estCost = 75 <= 100
	d3, err := limBudget.Allow(ctx, tenantBudget, 10) // +50 = 125 > 100
	if err != nil {
		t.Fatalf("budget Allow error: %v", err)
	}
	if d3.Allowed || d3.Reason != "daily_budget_exceeded" {
		t.Fatalf("expected daily_budget_exceeded, got %+v", d3)
	}
}
