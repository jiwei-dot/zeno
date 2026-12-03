package redact

import "strings"
import "testing"

func TestTextStripsCredentials(t *testing.T) {
	in := "Authorization: Bearer sk-supersecretkey x-api-key: abcdefghij boom"
	out := Text(in)
	if strings.Contains(out, "sk-supersecretkey") || strings.Contains(out, "abcdefghij") {
		t.Fatalf("credential survived: %s", out)
	}
}

func TestValueRedactsNestedArgs(t *testing.T) {
	got := Value(map[string]any{
		"cmd": "echo sk-livediskkey1234",
		"env": []any{"Authorization: Bearer tokentokentoken"},
	}).(map[string]any)
	if strings.Contains(got["cmd"].(string), "sk-livediskkey1234") {
		t.Fatalf("cmd not redacted: %#v", got)
	}
	row := got["env"].([]any)[0].(string)
	if strings.Contains(row, "tokentokentoken") {
		t.Fatalf("header not redacted: %s", row)
	}
}
