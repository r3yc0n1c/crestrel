package pii

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Span tracks original UTF-8 byte offsets for a WordPiece token.
type TokenSpan struct {
	ID    int64
	Start int
	End   int
}

// WordPieceTokenizer tokenizes UTF-8 text into BERT/DistilBERT WordPiece IDs with exact byte spans.
type WordPieceTokenizer struct {
	vocab       map[string]int64
	unkID       int64
	clsID       int64
	sepID       int64
	padID       int64
	doLowerCase bool
	maxInputLen int
}

// LoadWordPiece reads vocab.txt (and optional tokenizer_config.json) from a model directory.
func LoadWordPiece(modelDir string, maxLen int) (*WordPieceTokenizer, error) {
	if maxLen <= 0 {
		maxLen = 512
	}
	vocabPath := filepath.Join(modelDir, "vocab.txt")
	f, err := os.Open(vocabPath)
	if err != nil {
		return nil, fmt.Errorf("open vocab %s: %w", vocabPath, err)
	}
	defer f.Close()

	vocab := make(map[string]int64, 32000)
	scanner := bufio.NewScanner(f)
	var id int64
	hasUppercase := false
	for scanner.Scan() {
		tok := scanner.Text()
		vocab[tok] = id
		if !hasUppercase && !strings.HasPrefix(tok, "[") {
			for _, r := range tok {
				if unicode.IsUpper(r) {
					hasUppercase = true
					break
				}
			}
		}
		id++
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan vocab: %w", err)
	}

	doLower := !hasUppercase
	if rawCfg, err := os.ReadFile(filepath.Join(modelDir, "tokenizer_config.json")); err == nil {
		var tc struct {
			DoLowerCase *bool `json:"do_lower_case"`
		}
		if json.Unmarshal(rawCfg, &tc) == nil && tc.DoLowerCase != nil {
			doLower = *tc.DoLowerCase
		}
	}

	getOr := func(tok string, def int64) int64 {
		if v, ok := vocab[tok]; ok {
			return v
		}
		return def
	}

	return &WordPieceTokenizer{
		vocab:       vocab,
		unkID:       getOr("[UNK]", 100),
		clsID:       getOr("[CLS]", 101),
		sepID:       getOr("[SEP]", 102),
		padID:       getOr("[PAD]", 0),
		doLowerCase: doLower,
		maxInputLen: maxLen,
	}, nil
}

// Encode tokenizes text into input_ids, attention_mask, token_type_ids, and original UTF-8 byte spans.
func (t *WordPieceTokenizer) Encode(text string) (inputIDs []int64, attentionMask []int64, tokenTypeIDs []int64, spans []TokenSpan) {
	maxContent := t.maxInputLen - 2
	inputIDs = make([]int64, 0, min(len(text)/3+4, t.maxInputLen))
	spans = make([]TokenSpan, 0, cap(inputIDs))

	inputIDs = append(inputIDs, t.clsID)
	spans = append(spans, TokenSpan{ID: t.clsID, Start: -1, End: -1})

	words := basicSplit(text)
	for _, w := range words {
		if len(inputIDs)-1 >= maxContent {
			break
		}
		pieceText := w.text
		if t.doLowerCase {
			pieceText = strings.ToLower(pieceText)
		}
		subTokens := t.wordPieceWord(pieceText, w.start, w.end)
		for _, st := range subTokens {
			if len(inputIDs)-1 >= maxContent {
				break
			}
			inputIDs = append(inputIDs, st.ID)
			spans = append(spans, st)
		}
	}

	inputIDs = append(inputIDs, t.sepID)
	spans = append(spans, TokenSpan{ID: t.sepID, Start: -1, End: -1})

	attentionMask = make([]int64, len(inputIDs))
	tokenTypeIDs = make([]int64, len(inputIDs))
	for i := range attentionMask {
		attentionMask[i] = 1
	}
	return inputIDs, attentionMask, tokenTypeIDs, spans
}

type wordSlice struct {
	text  string
	start int
	end   int
}

// basicSplit splits on whitespace and isolates ASCII/Unicode punctuation while preserving exact UTF-8 byte offsets.
func basicSplit(text string) []wordSlice {
	var out []wordSlice
	wordStart := -1
	for i, r := range text {
		rLen := utf8.RuneLen(r)
		if unicode.IsSpace(r) {
			if wordStart >= 0 {
				out = append(out, wordSlice{text: text[wordStart:i], start: wordStart, end: i})
				wordStart = -1
			}
			continue
		}
		if isPunct(r) {
			if wordStart >= 0 {
				out = append(out, wordSlice{text: text[wordStart:i], start: wordStart, end: i})
				wordStart = -1
			}
			out = append(out, wordSlice{text: text[i : i+rLen], start: i, end: i + rLen})
			continue
		}
		if wordStart < 0 {
			wordStart = i
		}
	}
	if wordStart >= 0 {
		out = append(out, wordSlice{text: text[wordStart:], start: wordStart, end: len(text)})
	}
	return out
}

func isPunct(r rune) bool {
	if (r >= 33 && r <= 47) || (r >= 58 && r <= 64) || (r >= 91 && r <= 96) || (r >= 123 && r <= 126) {
		return true
	}
	return unicode.IsPunct(r)
}

func (t *WordPieceTokenizer) wordPieceWord(word string, origStart, origEnd int) []TokenSpan {
	if len(word) > 100 {
		return []TokenSpan{{ID: t.unkID, Start: origStart, End: origEnd}}
	}
	// Quick exact match fast-path avoids allocations on common words.
	if id, ok := t.vocab[word]; ok {
		return []TokenSpan{{ID: id, Start: origStart, End: origEnd}}
	}

	var result []TokenSpan
	start := 0
	isBad := false
	for start < len(word) {
		end := len(word)
		var matchedID int64 = -1
		for start < end {
			substr := word[start:end]
			if start > 0 {
				substr = "##" + substr
			}
			if id, ok := t.vocab[substr]; ok {
				matchedID = id
				break
			}
			// Step back by one rune boundary.
			_, lastLen := lastRuneLen(word[start:end])
			end -= lastLen
		}
		if matchedID < 0 {
			isBad = true
			break
		}
		// Map sub-piece span proportionally if lowercase changed byte length; otherwise exact.
		spanStart := origStart + start
		spanEnd := origStart + end
		if len(word) != origEnd-origStart {
			spanStart = origStart
			spanEnd = origEnd
		}
		result = append(result, TokenSpan{ID: matchedID, Start: spanStart, End: spanEnd})
		start = end
	}
	if isBad {
		return []TokenSpan{{ID: t.unkID, Start: origStart, End: origEnd}}
	}
	return result
}

func lastRuneLen(s string) (rune, int) {
	if len(s) == 0 {
		return 0, 0
	}
	for i := len(s) - 1; i >= 0; i-- {
		if (s[i] & 0xC0) != 0x80 {
			return rune(s[i]), len(s) - i
		}
	}
	return rune(s[0]), 1
}
