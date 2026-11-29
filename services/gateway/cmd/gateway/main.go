package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/crestrel/crestrel/services/gateway/internal/api"
	"github.com/crestrel/crestrel/services/gateway/internal/cache"
	"github.com/crestrel/crestrel/services/gateway/internal/canonical"
	"github.com/crestrel/crestrel/services/gateway/internal/config"
	"github.com/crestrel/crestrel/services/gateway/internal/pii"
	"github.com/crestrel/crestrel/services/gateway/internal/policy"
	"github.com/crestrel/crestrel/services/gateway/internal/proxy"
	"github.com/crestrel/crestrel/services/gateway/internal/ratelimit"
	"github.com/crestrel/crestrel/services/gateway/internal/replay"
	"github.com/crestrel/crestrel/services/gateway/internal/store"
)

func main() {
	cfg := config.LoadFromEnv()
	pol, err := config.LoadPolicy(cfg.PolicyPath)
	if err != nil {
		log.Printf("policy load warning (%s), using defaults: %v", cfg.PolicyPath, err)
		pol = config.DefaultPolicy()
	}
	if cfg.PIIMode != "" {
		pol.PII.Mode = cfg.PIIMode
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var st *store.Store
	if cfg.DatabaseURL != "" && cfg.DatabaseURL != "none" {
		st, err = store.New(ctx, cfg.DatabaseURL)
		if err != nil {
			log.Fatalf("postgres init failed: %v", err)
		}
		defer st.Close()
	}

	var lim *ratelimit.Limiter
	if cfg.RedisAddr != "" && cfg.RedisAddr != "none" {
		lim, err = ratelimit.NewLimiter(cfg.RedisAddr, pol.Budgets)
		if err != nil {
			if !pol.Budgets.FailOpen {
				log.Fatalf("redis init failed (budgets.fail_open=false): %v", err)
			}
			log.Printf("redis warning (%s), continuing fail-open: %v", cfg.RedisAddr, err)
		} else {
			defer lim.Close()
		}
	}

	var ner *pii.ONNXNER
	if n, err := pii.NewONNXNER(cfg.ORTLibPath, cfg.NERModelDir, pol.PII.NERThreshold); err == nil {
		ner = n
		defer ner.Close()
		log.Printf("loaded ONNX NER model from %s", cfg.NERModelDir)
	} else {
		log.Printf("ONNX NER disabled (regex mode active): %v", err)
	}
	scanner := pii.NewScanner(pol.PII.Mode, pol.PII.Entities, ner)

	var emb cache.Embedder = cache.HashEmbedder{}
	if e, err := cache.NewONNXEmbedder(cfg.ORTLibPath, cfg.EmbedModelDir); err == nil {
		emb = e
		defer e.Close()
		log.Printf("loaded ONNX BGE embedder from %s", cfg.EmbedModelDir)
	} else {
		log.Printf("ONNX BGE embedder fallback to hash embedder: %v", err)
	}
	semCache := cache.NewSemanticCache(st, emb, pol.Cache)

	polEng := policy.NewEngine(pol, cfg.HITLHMACSecret, st)
	proxyHandler := proxy.NewHandler(cfg, pol, st, scanner, lim, semCache, polEng)
	defer proxyHandler.Close()

	repEng := replay.NewEngine(st, scanner, polEng, func(c context.Context, rReq canonical.Request) (canonical.Response, error) {
		resp, _, err := proxyHandler.CallUpstreamWithFallback(c, rReq)
		return resp, err
	}, api.ExecuteSandboxTool)
	ctrl := api.NewControl(cfg, st, scanner, polEng, repEng)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", ctrl.Healthz)
	mux.HandleFunc("GET /v1/models", proxyHandler.HandleModels)
	mux.HandleFunc("POST /v1/chat/completions", proxyHandler.HandleOpenAIChat)
	mux.HandleFunc("POST /v1/messages", proxyHandler.HandleAnthropicMessages)
	mux.HandleFunc("POST /v1/embeddings", proxyHandler.HandleEmbeddings)

	mux.HandleFunc("POST /v1/tools/execute", ctrl.ExecuteTool)
	mux.HandleFunc("GET /v1/runs", ctrl.RequireAdminAuth(ctrl.ListRuns))
	mux.HandleFunc("GET /v1/runs/{id}/dag", ctrl.RequireAdminAuth(ctrl.GetRunDAG))
	mux.HandleFunc("POST /v1/runs/{id}/fork", ctrl.RequireAdminAuth(ctrl.ForkRun))
	mux.HandleFunc("GET /v1/approvals", ctrl.RequireAdminAuth(ctrl.ListApprovals))
	mux.HandleFunc("POST /v1/approvals/{token}/resolve", ctrl.ResolveApproval)
	mux.HandleFunc("GET /v1/policies", ctrl.RequireAdminAuth(ctrl.GetPolicies))
	mux.HandleFunc("GET /v1/metrics/summary", ctrl.RequireAdminAuth(ctrl.GetMetricsSummary))

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           api.WithCORS(cfg.CORSOrigins, mux),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shCtx)
	}()

	log.Printf("Crestrel Gateway listening on %s (upstream=%s)", cfg.ListenAddr, cfg.UpstreamURL)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Printf("server error: %v", err)
		os.Exit(1)
	}
}
