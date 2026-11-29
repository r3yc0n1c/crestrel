package pii

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode"

	"github.com/crestrel/crestrel/services/gateway/internal/canonical"
)

type Mode string

const (
	ModeRegex  Mode = "regex"
	ModeHybrid Mode = "hybrid"
	ModeStrict Mode = "strict"
)

type Scanner struct {
	mode    Mode
	enabled map[string]bool
	ner     *ONNXNER
}

// NewScanner builds a PII firewall combining deterministic regex/Luhn rules and optional ONNX NER.
func NewScanner(mode string, entities []string, ner *ONNXNER) *Scanner {
	m := Mode(strings.ToLower(strings.TrimSpace(mode)))
	if m != ModeRegex && m != ModeStrict {
		m = ModeHybrid
	}
	enabled := make(map[string]bool, len(entities))
	for _, e := range entities {
		enabled[strings.ToUpper(strings.TrimSpace(e))] = true
	}
	return &Scanner{
		mode:    m,
		enabled: enabled,
		ner:     ner,
	}
}

func (s *Scanner) Close() error {
	if s != nil && s.ner != nil {
		return s.ner.Close()
	}
	return nil
}

func (s *Scanner) HasNER() bool {
	return s != nil && s.ner != nil
}

// ScanText scans text and returns redacted text plus non-sensitive redaction metadata.
func (s *Scanner) ScanText(text string) (string, []Finding) {
	if text == "" {
		return "", nil
	}
	findings := scanRegex(text, s.enabled)

	runNER := s.ner != nil && (s.mode == ModeStrict || (s.mode == ModeHybrid && shouldRunNERHeuristic(text)))
	if runNER {
		if nerFindings, err := s.ner.Detect(text, s.enabled); err == nil {
			findings = append(findings, nerFindings...)
		}
	}

	if len(findings) == 0 {
		return text, nil
	}

	merged := mergeFindings(findings)
	counts := make(map[string]int, 4)
	var sb strings.Builder
	sb.Grow(len(text))
	cursor := 0
	for _, f := range merged {
		if f.Start < cursor {
			continue
		}
		sb.WriteString(text[cursor:f.Start])
		counts[f.Type]++
		fmt.Fprintf(&sb, "[REDACTED:%s:%d]", f.Type, counts[f.Type])
		cursor = f.End
	}
	sb.WriteString(text[cursor:])
	return sb.String(), merged
}

// ScanMessages redacts outbound message content, names, and tool arguments while preserving structure.
func (s *Scanner) ScanMessages(msgs []canonical.Message) ([]canonical.Message, []Finding) {
	out := make([]canonical.Message, len(msgs))
	var all []Finding
	for i, m := range msgs {
		copied := m
		redacted, f := s.ScanText(m.Content)
		copied.Content = redacted
		all = append(all, f...)

		if copied.Name != "" {
			copied.Name, f = s.ScanText(copied.Name)
			all = append(all, f...)
		}

		if len(m.ToolCalls) > 0 {
			copied.ToolCalls = make([]canonical.ToolCall, len(m.ToolCalls))
			for j, tc := range m.ToolCalls {
				tcCopy := tc
				tcCopy.Arguments, f = s.ScanJSONPayload(tc.Arguments)
				copied.ToolCalls[j] = tcCopy
				all = append(all, f...)
			}
		}
		out[i] = copied
	}
	return out, all
}

// ScanJSONPayload redacts string values inside JSON without breaking JSON syntax.
func (s *Scanner) ScanJSONPayload(raw string) (string, []Finding) {
	if strings.TrimSpace(raw) == "" {
		return raw, nil
	}
	var doc any
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return s.ScanText(raw)
	}
	var all []Finding
	redactedDoc := s.walkJSON(doc, &all)
	b, err := json.Marshal(redactedDoc)
	if err != nil {
		return raw, all
	}
	return string(b), all
}

func (s *Scanner) walkJSON(v any, all *[]Finding) any {
	switch val := v.(type) {
	case string:
		red, f := s.ScanText(val)
		*all = append(*all, f...)
		return red
	case map[string]any:
		res := make(map[string]any, len(val))
		for k, item := range val {
			res[k] = s.walkJSON(item, all)
		}
		return res
	case []any:
		res := make([]any, len(val))
		for i, item := range val {
			res[i] = s.walkJSON(item, all)
		}
		return res
	default:
		return v
	}
}

func mergeFindings(findings []Finding) []Finding {
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].Start != findings[j].Start {
			return findings[i].Start < findings[j].Start
		}
		// Prefer Tier 1 regex over NER on identical start offsets, then longer span.
		if findings[i].Tier != findings[j].Tier {
			return findings[i].Tier == "regex"
		}
		return findings[i].End > findings[j].End
	})

	var merged []Finding
	for _, f := range findings {
		if f.Start < 0 || f.End <= f.Start {
			continue
		}
		if len(merged) > 0 && f.Start < merged[len(merged)-1].End {
			// Skip overlapping lower-priority match.
			continue
		}
		merged = append(merged, f)
	}
	return merged
}

// shouldRunNERHeuristic triggers ONNX NER whenever any word begins with an uppercase rune (including index 0).
func shouldRunNERHeuristic(text string) bool {
	if len(text) < 6 || len(text) > 16384 {
		return false
	}
	inWord := false
	for _, r := range text {
		if unicode.IsSpace(r) {
			inWord = false
			continue
		}
		if !inWord {
			inWord = true
			if unicode.IsUpper(r) {
				return true
			}
		}
	}
	return false
}
