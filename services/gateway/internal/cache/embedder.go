package cache

import (
	"fmt"
	"hash/fnv"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/crestrel/crestrel/services/gateway/internal/ortenv"
	"github.com/crestrel/crestrel/services/gateway/internal/pii"
	ort "github.com/yalue/onnxruntime_go"
)

const EmbedDims = 384

type Embedder interface {
	Embed(text string) ([]float32, error)
	IsONNX() bool
	Close() error
}

// ONNXEmbedder computes 384-dim L2-normalized CLS embeddings using BAAI/bge-small-en-v1.5.
type ONNXEmbedder struct {
	tok     *pii.WordPieceTokenizer
	session *ort.DynamicAdvancedSession
}

func NewONNXEmbedder(ortLibPath, modelDir string) (*ONNXEmbedder, error) {
	modelPath := filepath.Join(modelDir, "model.onnx")
	if _, err := os.Stat(modelPath); err != nil {
		return nil, fmt.Errorf("embedder model missing at %s: %w", modelPath, err)
	}
	if err := ortenv.EnsureInitialized(ortLibPath); err != nil {
		return nil, err
	}
	tok, err := pii.LoadWordPiece(modelDir, 512)
	if err != nil {
		return nil, err
	}

	opts, err := ort.NewSessionOptions()
	if err != nil {
		return nil, fmt.Errorf("create ort options: %w", err)
	}
	defer opts.Destroy()
	_ = opts.SetIntraOpNumThreads(2)
	_ = opts.SetInterOpNumThreads(1)

	sess, err := ort.NewDynamicAdvancedSession(
		modelPath,
		[]string{"input_ids", "attention_mask", "token_type_ids"},
		[]string{"last_hidden_state"},
		opts,
	)
	if err != nil {
		return nil, fmt.Errorf("load bge onnx session: %w", err)
	}
	return &ONNXEmbedder{tok: tok, session: sess}, nil
}

func (e *ONNXEmbedder) IsONNX() bool { return true }

func (e *ONNXEmbedder) Close() error {
	if e != nil && e.session != nil {
		return e.session.Destroy()
	}
	return nil
}

func (e *ONNXEmbedder) Embed(text string) ([]float32, error) {
	inputIDs, attnMask, typeIDs, _ := e.tok.Encode(text)
	seqLen := len(inputIDs)
	shape := ort.NewShape(1, int64(seqLen))

	idT, err := ort.NewTensor(shape, inputIDs)
	if err != nil {
		return nil, err
	}
	defer idT.Destroy()

	maskT, err := ort.NewTensor(shape, attnMask)
	if err != nil {
		return nil, err
	}
	defer maskT.Destroy()

	typeT, err := ort.NewTensor(shape, typeIDs)
	if err != nil {
		return nil, err
	}
	defer typeT.Destroy()

	outT, err := ort.NewEmptyTensor[float32](ort.NewShape(1, int64(seqLen), EmbedDims))
	if err != nil {
		return nil, err
	}
	defer outT.Destroy()

	if err := e.session.Run([]ort.Value{idT, maskT, typeT}, []ort.Value{outT}); err != nil {
		return nil, fmt.Errorf("run bge onnx: %w", err)
	}

	data := outT.GetData()
	if len(data) < EmbedDims {
		return nil, fmt.Errorf("unexpected embedding output len %d", len(data))
	}
	vec := make([]float32, EmbedDims)
	copy(vec, data[:EmbedDims])
	l2Normalize(vec)
	return vec, nil
}

// HashEmbedder provides deterministic L2-normalized 384-dim trigram embeddings when ONNX weights are omitted.
type HashEmbedder struct{}

func (HashEmbedder) IsONNX() bool { return false }
func (HashEmbedder) Close() error { return nil }

func (HashEmbedder) Embed(text string) ([]float32, error) {
	vec := make([]float32, EmbedDims)
	norm := strings.ToLower(strings.TrimSpace(text))
	if len(norm) == 0 {
		vec[0] = 1
		return vec, nil
	}
	words := strings.FieldsSeq(norm)
	for w := range words {
		h := fnv.New32a()
		_, _ = h.Write([]byte(w))
		idx := int(h.Sum32() % EmbedDims)
		vec[idx] += 1.0
		if len(w) >= 3 {
			for i := 0; i <= len(w)-3; i++ {
				h.Reset()
				_, _ = h.Write([]byte(w[i : i+3]))
				vec[int(h.Sum32()%EmbedDims)] += 0.5
			}
		}
	}
	l2Normalize(vec)
	return vec, nil
}

func l2Normalize(v []float32) {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 {
		return
	}
	inv := float32(1.0 / math.Sqrt(sum))
	for i := range v {
		v[i] *= inv
	}
}

func CosineSimilarity(a, b []float32) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
	}
	return dot
}
