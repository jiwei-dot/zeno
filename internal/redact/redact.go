package redact

import (
	"encoding/json"
	"regexp"
	"strings"
)

var (
	authHeader = regexp.MustCompile(`(?i)(authorization\s*[:=]\s*)(bearer\s+)?\S+`)
	apiKeyHdr  = regexp.MustCompile(`(?i)(x-api-key\s*[:=]\s*)\S+`)
	bearerTok  = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._\-+/=]{8,}\b`)
	skToken    = regexp.MustCompile(`\bsk-[A-Za-z0-9_\-]{8,}\b`)
)

// Text removes credential material from a log or event string.
// It is a filter at the write site, not a guarantee against every encoding.
func Text(s string) string {
	s = authHeader.ReplaceAllString(s, "${1}[redacted]")
	s = apiKeyHdr.ReplaceAllString(s, "${1}[redacted]")
	s = bearerTok.ReplaceAllString(s, "Bearer [redacted]")
	s = skToken.ReplaceAllString(s, "[redacted]")
	return s
}

// Value walks JSON-like structures and redacts every string.
func Value(v any) any {
	if v == nil {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return Text(strings.TrimSpace(stringify(v)))
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return Text(string(raw))
	}
	return walk(decoded)
}

func walk(v any) any {
	switch t := v.(type) {
	case string:
		return Text(t)
	case map[string]any:
		for k, child := range t {
			t[k] = walk(child)
		}
		return t
	case []any:
		for i, child := range t {
			t[i] = walk(child)
		}
		return t
	default:
		return v
	}
}

func stringify(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}
