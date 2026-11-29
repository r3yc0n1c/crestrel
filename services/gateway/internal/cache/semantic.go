package cache

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/crestrel/crestrel/services/gateway/internal/config"
	"github.com/crestrel/crestrel/services/gateway/internal/store"
)

type Hit struct {
	Payload    json.RawMessage
	Tier       string // l1_exact | l2_semantic
	Similarity float64
}

type l1Entry struct {
	payload   json.RawMessage
	expiresAt time.Time
}

// SemanticCache implements sub-ms L1 exact prompt-hash lookup backed by L2 pgvector HNSW similarity search.
type SemanticCache struct {
	store    *store.Store
	embedder Embedder
	policy   config.CachePolicy

	mu   sync.RWMutex
	l1   map[string]l1Entry
	keys []string
}

func NewSemanticCache(st *store.Store, emb Embedder, policy config.CachePolicy) *SemanticCache {
	maxEntries := policy.L1MaxEntries
	if maxEntries <= 0 {
		maxEntries = 4096
	}
	return &SemanticCache{
		store:    st,
		embedder: emb,
		policy:   policy,
		l1:       make(map[string]l1Entry, min(maxEntries, 512)),
		keys:     make([]string, 0, min(maxEntries, 512)),
	}
}

func (c *SemanticCache) IsCacheable(temp *float64, stream bool) bool {
	if c == nil || !c.policy.Enabled || stream {
		return false
	}
	if temp != nil && *temp > c.policy.MaxTemperature {
		return false
	}
	return true
}

func l1Key(tenantID, model, specHash, promptHash string) string {
	return tenantID + "\x00" + model + "\x00" + specHash + "\x00" + promptHash
}

func (c *SemanticCache) Embed(text string) ([]float32, error) {
	if c == nil || c.embedder == nil {
		return HashEmbedder{}.Embed(text)
	}
	return c.embedder.Embed(text)
}

func (c *SemanticCache) Lookup(ctx context.Context, tenantID, model, specHash, promptHash, redactedPrompt string) (Hit, []float32, bool, error) {
	if c == nil || !c.policy.Enabled {
		return Hit{}, nil, false, nil
	}

	// L1 exact redacted-prompt hash check (<100us).
	key := l1Key(tenantID, model, specHash, promptHash)
	now := time.Now()
	c.mu.RLock()
	ent, ok := c.l1[key]
	c.mu.RUnlock()
	if ok && now.Before(ent.expiresAt) {
		return Hit{Payload: ent.payload, Tier: "l1_exact", Similarity: 1.0}, nil, true, nil
	}

	if c.embedder == nil {
		return Hit{}, nil, false, nil
	}
	emb, err := c.embedder.Embed(redactedPrompt)
	if err != nil {
		return Hit{}, nil, false, err
	}

	if c.store != nil {
		pgHit, found, err := c.store.LookupSemanticCache(ctx, tenantID, model, specHash, emb, c.policy.SimilarityThreshold)
		if err != nil {
			return Hit{}, emb, false, err
		}
		if found {
			c.putL1(key, pgHit.ResponsePayload)
			return Hit{
				Payload:    pgHit.ResponsePayload,
				Tier:       "l2_semantic",
				Similarity: pgHit.Similarity,
			}, emb, true, nil
		}
	}
	return Hit{}, emb, false, nil
}

func (c *SemanticCache) Put(ctx context.Context, tenantID, model, specHash, promptHash, redactedPrompt string, payload []byte, precomputedEmb []float32) error {
	if c == nil || !c.policy.Enabled {
		return nil
	}
	key := l1Key(tenantID, model, specHash, promptHash)
	c.putL1(key, payload)

	if c.store == nil || c.embedder == nil {
		return nil
	}
	emb := precomputedEmb
	if len(emb) == 0 {
		var err error
		emb, err = c.embedder.Embed(redactedPrompt)
		if err != nil {
			return err
		}
	}
	ttl := time.Duration(c.policy.TTLSeconds) * time.Second
	if ttl <= 0 {
		ttl = time.Hour
	}
	return c.store.PutSemanticCache(ctx, tenantID, model, specHash, promptHash, redactedPrompt, payload, emb, ttl)
}

func (c *SemanticCache) putL1(key string, payload json.RawMessage) {
	maxEntries := c.policy.L1MaxEntries
	if maxEntries <= 0 {
		maxEntries = 4096
	}
	ttl := time.Duration(c.policy.TTLSeconds) * time.Second
	if ttl <= 0 {
		ttl = time.Hour
	}

	copied := make([]byte, len(payload))
	copy(copied, payload)

	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.l1[key]; !exists {
		if len(c.keys) >= maxEntries {
			evict := c.keys[0]
			c.keys = c.keys[1:]
			delete(c.l1, evict)
		}
		c.keys = append(c.keys, key)
	}
	c.l1[key] = l1Entry{
		payload:   copied,
		expiresAt: time.Now().Add(ttl),
	}
}
