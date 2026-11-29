package ratelimit

import (
	"context"
	_ "embed"
	"fmt"
	"time"

	"github.com/crestrel/crestrel/services/gateway/internal/config"
	"github.com/redis/go-redis/v9"
)

//go:embed token_bucket.lua
var tokenBucketLua string

type Decision struct {
	Allowed   bool
	Remaining int64
	RetryMs   int64
	Reason    string
}

type Limiter struct {
	rdb    *redis.Client
	script *redis.Script
	policy config.BudgetPolicy
}

func NewLimiter(redisAddr string, policy config.BudgetPolicy) (*Limiter, error) {
	rdb := redis.NewClient(&redis.Options{
		Addr:         redisAddr,
		DialTimeout:  2 * time.Second,
		ReadTimeout:  1 * time.Second,
		WriteTimeout: 1 * time.Second,
		PoolSize:     128,
		MinIdleConns: 32,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		_ = rdb.Close()
		return nil, fmt.Errorf("ping redis %s: %w", redisAddr, err)
	}
	return &Limiter{
		rdb:    rdb,
		script: redis.NewScript(tokenBucketLua),
		policy: policy,
	}, nil
}

func (l *Limiter) Close() error {
	if l != nil && l.rdb != nil {
		return l.rdb.Close()
	}
	return nil
}

func (l *Limiter) Ping(ctx context.Context) error {
	return l.rdb.Ping(ctx).Err()
}

// Allow checks per-tenant token bucket + daily microdollar ceiling atomically in one EVALSHA call.
func (l *Limiter) Allow(ctx context.Context, tenantID string, estimatedTokens int64) (Decision, error) {
	if l == nil || l.rdb == nil {
		return Decision{Allowed: true, Reason: "disabled"}, nil
	}
	if estimatedTokens < 1 {
		estimatedTokens = 1
	}
	day := time.Now().UTC().Format("2006-01-02")
	rlKey := "crestrel:rl:" + tenantID
	budgetKey := "crestrel:budget:" + tenantID + ":" + day

	refillPerSec := float64(l.policy.DefaultTPM) / 60.0
	if refillPerSec <= 0 {
		refillPerSec = 1000
	}
	burst := l.policy.DefaultBurst
	if burst <= 0 {
		burst = 4000
	}
	estCost := (estimatedTokens * l.policy.CostPer1kInputMicros) / 1000

	res, err := l.script.Run(ctx, l.rdb, []string{rlKey, budgetKey},
		burst,
		refillPerSec,
		estimatedTokens,
		l.policy.DailyCostMicros,
		estCost,
		3600,
	).Slice()
	if err != nil {
		if l.policy.FailOpen {
			return Decision{Allowed: true, Reason: "redis_fail_open"}, nil
		}
		return Decision{}, fmt.Errorf("eval rate limit script: %w", err)
	}
	if len(res) < 4 {
		return Decision{}, fmt.Errorf("unexpected lua response length %d", len(res))
	}

	allowed, _ := res[0].(int64)
	remaining, _ := res[1].(int64)
	retryMs, _ := res[2].(int64)
	reason, _ := res[3].(string)
	return Decision{
		Allowed:   allowed == 1,
		Remaining: remaining,
		RetryMs:   retryMs,
		Reason:    reason,
	}, nil
}

// ReconcileBudget adjusts daily microdollar spend after actual upstream token usage is known.
func (l *Limiter) ReconcileBudget(ctx context.Context, tenantID string, deltaMicros int64) {
	if l == nil || l.rdb == nil || deltaMicros == 0 {
		return
	}
	day := time.Now().UTC().Format("2006-01-02")
	budgetKey := "crestrel:budget:" + tenantID + ":" + day
	_ = l.rdb.IncrBy(ctx, budgetKey, deltaMicros).Err()
}
