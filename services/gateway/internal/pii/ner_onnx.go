package pii

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/crestrel/crestrel/services/gateway/internal/ortenv"
	ort "github.com/yalue/onnxruntime_go"
)

// ONNXNER runs DistilBERT token classification in-process via onnxruntime_go.
type ONNXNER struct {
	tok       *WordPieceTokenizer
	session   *ort.DynamicAdvancedSession
	id2label  map[int]string
	numLabels int
	threshold float32
}

func NewONNXNER(ortLibPath, modelDir string, threshold float32) (*ONNXNER, error) {
	if modelDir == "" {
		return nil, fmt.Errorf("ner model dir is empty")
	}
	modelPath := filepath.Join(modelDir, "model.onnx")
	if _, err := os.Stat(modelPath); err != nil {
		return nil, fmt.Errorf("ner model missing at %s: %w", modelPath, err)
	}
	if err := ortenv.EnsureInitialized(ortLibPath); err != nil {
		return nil, err
	}

	tok, err := LoadWordPiece(modelDir, 256)
	if err != nil {
		return nil, err
	}

	cfgRaw, err := os.ReadFile(filepath.Join(modelDir, "config.json"))
	if err != nil {
		return nil, fmt.Errorf("read ner config.json: %w", err)
	}
	var cfg struct {
		ID2Label map[string]string `json:"id2label"`
	}
	if err := json.Unmarshal(cfgRaw, &cfg); err != nil {
		return nil, fmt.Errorf("parse ner config.json: %w", err)
	}
	id2label := make(map[int]string, len(cfg.ID2Label))
	for k, v := range cfg.ID2Label {
		var idx int
		if _, err := fmt.Sscanf(k, "%d", &idx); err == nil {
			id2label[idx] = v
		}
	}
	if len(id2label) == 0 {
		return nil, fmt.Errorf("ner config.json missing id2label")
	}

	opts, err := ort.NewSessionOptions()
	if err != nil {
		return nil, fmt.Errorf("create ort session options: %w", err)
	}
	defer opts.Destroy()
	_ = opts.SetIntraOpNumThreads(2)
	_ = opts.SetInterOpNumThreads(1)

	sess, err := ort.NewDynamicAdvancedSession(
		modelPath,
		[]string{"input_ids", "attention_mask"},
		[]string{"logits"},
		opts,
	)
	if err != nil {
		return nil, fmt.Errorf("load ner onnx session: %w", err)
	}

	if threshold <= 0 {
		threshold = 0.80
	}
	return &ONNXNER{
		tok:       tok,
		session:   sess,
		id2label:  id2label,
		numLabels: len(id2label),
		threshold: threshold,
	}, nil
}

func (n *ONNXNER) Close() error {
	if n != nil && n.session != nil {
		return n.session.Destroy()
	}
	return nil
}

// Detect finds named-entity spans across arbitrary-length text using 900-byte whitespace-aligned chunks.
func (n *ONNXNER) Detect(text string, enabled map[string]bool) ([]Finding, error) {
	if n == nil || n.session == nil || strings.TrimSpace(text) == "" {
		return nil, nil
	}
	const chunkSize = 900
	if len(text) <= chunkSize {
		return n.detectChunk(text, 0, enabled)
	}

	var all []Finding
	offset := 0
	for offset < len(text) {
		end := min(offset+chunkSize, len(text))
		if end < len(text) {
			if ws := strings.LastIndexAny(text[offset:end], " \n\t"); ws > 200 {
				end = offset + ws + 1
			}
		}
		chunkFindings, err := n.detectChunk(text[offset:end], offset, enabled)
		if err != nil {
			return all, err
		}
		all = append(all, chunkFindings...)
		offset = end
	}
	return all, nil
}

func (n *ONNXNER) detectChunk(text string, baseOffset int, enabled map[string]bool) ([]Finding, error) {
	inputIDs, attnMask, _, spans := n.tok.Encode(text)
	seqLen := len(inputIDs)
	if seqLen <= 2 {
		return nil, nil
	}

	shape := ort.NewShape(1, int64(seqLen))
	idTensor, err := ort.NewTensor(shape, inputIDs)
	if err != nil {
		return nil, fmt.Errorf("alloc input_ids tensor: %w", err)
	}
	defer idTensor.Destroy()

	maskTensor, err := ort.NewTensor(shape, attnMask)
	if err != nil {
		return nil, fmt.Errorf("alloc attention_mask tensor: %w", err)
	}
	defer maskTensor.Destroy()

	outShape := ort.NewShape(1, int64(seqLen), int64(n.numLabels))
	outTensor, err := ort.NewEmptyTensor[float32](outShape)
	if err != nil {
		return nil, fmt.Errorf("alloc logits tensor: %w", err)
	}
	defer outTensor.Destroy()

	if err := n.session.Run([]ort.Value{idTensor, maskTensor}, []ort.Value{outTensor}); err != nil {
		return nil, fmt.Errorf("run ner onnx: %w", err)
	}

	logits := outTensor.GetData()
	findings := decodeBIOFindings(text, spans, logits, n.numLabels, n.id2label, n.threshold, enabled)
	if baseOffset > 0 {
		for i := range findings {
			findings[i].Start += baseOffset
			findings[i].End += baseOffset
		}
	}
	return findings, nil
}

func decodeBIOFindings(text string, spans []TokenSpan, logits []float32, numLabels int, id2label map[int]string, threshold float32, enabled map[string]bool) []Finding {
	var out []Finding
	curType := ""
	curStart := -1
	curEnd := -1
	var curScoreSum float32
	curCount := 0

	flush := func() {
		if curType == "" || curStart < 0 || curEnd <= curStart {
			curType = ""
			return
		}
		avgScore := curScoreSum / float32(curCount)
		if (len(enabled) == 0 || enabled[curType]) && avgScore >= threshold {
			out = append(out, Finding{
				Type:  curType,
				Tier:  "ner",
				Start: curStart,
				End:   curEnd,
				Hash:  hashSecret(text[curStart:curEnd]),
				Score: avgScore,
			})
		}
		curType = ""
		curStart = -1
		curEnd = -1
		curScoreSum = 0
		curCount = 0
	}

	for i, sp := range spans {
		if sp.Start < 0 || sp.End <= sp.Start || sp.End > len(text) {
			flush()
			continue
		}
		offset := i * numLabels
		if offset+numLabels > len(logits) {
			break
		}
		bestID, bestProb := argmaxSoftmax(logits[offset : offset+numLabels])
		label := id2label[bestID]
		if label == "" || label == "O" || bestProb < 0.50 {
			flush()
			continue
		}
		bioPrefix, entType, ok := strings.Cut(label, "-")
		if !ok {
			flush()
			continue
		}

		if bioPrefix == "I" && curType == entType && sp.Start-curEnd <= 1 {
			curEnd = sp.End
			curScoreSum += bestProb
			curCount++
			continue
		}
		if bioPrefix == "B" && curType == entType && sp.Start == curEnd {
			// Subword continuation inside single token span.
			curEnd = sp.End
			curScoreSum += bestProb
			curCount++
			continue
		}
		flush()
		curType = entType
		curStart = sp.Start
		curEnd = sp.End
		curScoreSum = bestProb
		curCount = 1
	}
	flush()
	return out
}

func argmaxSoftmax(logits []float32) (int, float32) {
	maxLogit := logits[0]
	maxIdx := 0
	for i := 1; i < len(logits); i++ {
		if logits[i] > maxLogit {
			maxLogit = logits[i]
			maxIdx = i
		}
	}
	var sum float64
	for _, v := range logits {
		sum += math.Exp(float64(v - maxLogit))
	}
	prob := float32(1.0 / sum)
	return maxIdx, prob
}
