package cache

import (
	"context"
	"os"
	"testing"

	"github.com/crestrel/crestrel/services/gateway/internal/config"
)

func TestL1CacheAndONNXEmbedder(t *testing.T) {
	var emb Embedder = HashEmbedder{}
	modelDir := "../../../../models/bge-small-en-v1.5"
	ortLib := "/usr/lib/x86_64-linux-gnu/libonnxruntime.so.1.23.2"
	if _, err := os.Stat(modelDir + "/model.onnx"); err == nil {
		if _, err := os.Stat(ortLib); err == nil {
			e, err := NewONNXEmbedder(ortLib, modelDir)
			if err != nil {
				t.Fatalf("NewONNXEmbedder failed: %v", err)
			}
			defer e.Close()
			emb = e
		}
	}

	v1, err := emb.Embed("How do I reset my production Postgres password?")
	if err != nil || len(v1) != EmbedDims {
		t.Fatalf("unexpected v1 embed: len=%d err=%v", len(v1), err)
	}
	v2, _ := emb.Embed("How can I reset the Postgres password in production?")
	v3, _ := emb.Embed("Bananas and tropical smoothies recipe")

	simClose := CosineSimilarity(v1, v2)
	simFar := CosineSimilarity(v1, v3)
	if simClose <= simFar {
		t.Fatalf("expected similar query cosine (%f) > unrelated (%f) [onnx=%v]", simClose, simFar, emb.IsONNX())
	}

	sc := NewSemanticCache(nil, emb, config.CachePolicy{
		Enabled:             true,
		SimilarityThreshold: 0.90,
		TTLSeconds:          60,
		L1MaxEntries:        8,
	})
	ctx := context.Background()
	if err := sc.Put(ctx, "t1", "m1", "spec1", "h1", "hello", []byte(`{"ok":true}`), v1); err != nil {
		t.Fatalf("Put failed: %v", err)
	}
	hit, _, ok, err := sc.Lookup(ctx, "t1", "m1", "spec1", "h1", "hello")
	if err != nil || !ok || hit.Tier != "l1_exact" {
		t.Fatalf("expected l1_exact hit, ok=%v tier=%s err=%v", ok, hit.Tier, err)
	}
	if _, _, okSpec, _ := sc.Lookup(ctx, "t1", "m1", "spec2", "h1", "hello"); okSpec {
		t.Fatalf("expected different specHash to miss L1 cache")
	}
}
