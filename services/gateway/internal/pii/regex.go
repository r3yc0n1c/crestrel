package pii

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
)

type Finding struct {
	Type  string  `json:"type"`
	Tier  string  `json:"tier"` // regex | ner
	Start int     `json:"start"`
	End   int     `json:"end"`
	Hash  string  `json:"hash"`
	Score float32 `json:"score"`
}

type patternRule struct {
	entityType string
	re         *regexp.Regexp
	validator  func(string) bool
}

var tier1Rules = []patternRule{
	{
		entityType: "PEM",
		re:         regexp.MustCompile(`-----BEGIN [A-Z0-9 ]+PRIVATE KEY-----[\s\S]+?-----END [A-Z0-9 ]+PRIVATE KEY-----`),
	},
	{
		entityType: "JWT",
		re:         regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`),
	},
	{
		entityType: "API_KEY",
		re:         regexp.MustCompile(`\b(?:sk-(?:proj-|ant-)?[A-Za-z0-9_-]{20,}|AKIA[0-9A-Z]{16}|ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|xox[baprs]-[A-Za-z0-9-]{12,})\b`),
	},
	{
		entityType: "API_KEY",
		re:         regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{20,}`),
	},
	{
		entityType: "SSN",
		re:         regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`),
	},
	{
		entityType: "CREDIT_CARD",
		re:         regexp.MustCompile(`\b(?:\d[ -]*?){13,19}\b`),
		validator:  validLuhn,
	},
	{
		entityType: "EMAIL",
		re:         regexp.MustCompile(`\b[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}\b`),
	},
	{
		entityType: "PHONE",
		re:         regexp.MustCompile(`(?:\+?1[-.\s]?)?\(?\d{3}\)?[-.\s]\d{3}[-.\s]\d{4}\b`),
	},
	{
		entityType: "IPV4",
		re:         regexp.MustCompile(`\b(?:(?:25[0-5]|2[0-4]\d|[01]?\d\d?)\.){3}(?:25[0-5]|2[0-4]\d|[01]?\d\d?)\b`),
		validator:  isNonLoopbackIPv4,
	},
}

func scanRegex(text string, enabled map[string]bool) []Finding {
	hasDigit := false
	hasAt := false
	hasDash := false
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c >= '0' && c <= '9' {
			hasDigit = true
		} else if c == '@' {
			hasAt = true
		} else if c == '-' || c == '_' || c == '.' {
			hasDash = true
		}
	}
	var findings []Finding
	for _, r := range tier1Rules {
		if len(enabled) > 0 && !enabled[r.entityType] {
			continue
		}
		switch r.entityType {
		case "EMAIL":
			if !hasAt {
				continue
			}
		case "SSN", "CREDIT_CARD", "PHONE", "IPV4":
			if !hasDigit {
				continue
			}
		case "PEM", "JWT":
			if !hasDash {
				continue
			}
		}
		matches := r.re.FindAllStringIndex(text, -1)
		for _, m := range matches {
			val := text[m[0]:m[1]]
			if r.validator != nil && !r.validator(val) {
				continue
			}
			findings = append(findings, Finding{
				Type:  r.entityType,
				Tier:  "regex",
				Start: m[0],
				End:   m[1],
				Hash:  hashSecret(val),
				Score: 1.0,
			})
		}
	}
	return findings
}

func validLuhn(raw string) bool {
	var digits [20]int
	n := 0
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c >= '0' && c <= '9' {
			if n >= len(digits) {
				return false
			}
			digits[n] = int(c - '0')
			n++
		} else if c != ' ' && c != '-' {
			return false
		}
	}
	if n < 13 || n > 19 {
		return false
	}
	sum := 0
	dbl := false
	for i := n - 1; i >= 0; i-- {
		d := digits[i]
		if dbl {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
		dbl = !dbl
	}
	return sum%10 == 0
}

func isNonLoopbackIPv4(ip string) bool {
	return ip != "127.0.0.1" && ip != "0.0.0.0" && !strings.HasPrefix(ip, "255.")
}

func hashSecret(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}
