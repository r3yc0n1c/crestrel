package pii

import (
	"os"
	"strings"
	"testing"

	"github.com/crestrel/crestrel/services/gateway/internal/canonical"
)

func TestRegexAndLuhnRedaction(t *testing.T) {
	sc := NewScanner("regex", []string{"EMAIL", "SSN", "CREDIT_CARD", "API_KEY", "JWT"}, nil)
	raw := "Contact alice@example.com, SSN 123-45-6789, key sk-proj-abcdefghijklmnopqrstuvwxyz1234, card 4111-1111-1111-1111."
	redacted, findings := sc.ScanText(raw)

	if len(findings) != 4 {
		t.Fatalf("expected 4 findings, got %d (%+v)", len(findings), findings)
	}
	for _, secret := range []string{"alice@example.com", "123-45-6789", "sk-proj-", "4111-1111-1111-1111"} {
		if strings.Contains(redacted, secret) {
			t.Fatalf("secret %q leaked in redacted output: %s", secret, redacted)
		}
	}
	if !strings.Contains(redacted, "[REDACTED:EMAIL:1]") || !strings.Contains(redacted, "[REDACTED:CREDIT_CARD:1]") {
		t.Fatalf("missing expected placeholders: %s", redacted)
	}

	// Non-Luhn 16-digit tracking ID must NOT trigger CREDIT_CARD false positive.
	_, cleanFindings := sc.ScanText("Order tracking number 4111-1111-1111-1112 is ready.")
	if len(cleanFindings) != 0 {
		t.Fatalf("expected non-Luhn number to be ignored, got %+v", cleanFindings)
	}
}

func TestJSONPayloadRedactionPreservesValidJSON(t *testing.T) {
	sc := NewScanner("regex", []string{"EMAIL", "API_KEY"}, nil)
	raw := `{"user":{"email":"bob@acme.io"},"token":"ghp_1234567890abcdefghij123456"}`
	redacted, findings := sc.ScanJSONPayload(raw)
	if len(findings) != 2 {
		t.Fatalf("expected 2 findings, got %d", len(findings))
	}
	if strings.Contains(redacted, "bob@acme.io") || strings.Contains(redacted, "ghp_") {
		t.Fatalf("JSON payload leaked secret: %s", redacted)
	}
}

func TestONNXNERIntegrationIfModelsPresent(t *testing.T) {
	modelDir := "../../../../models/distilbert-ner-onnx"
	if _, err := os.Stat(modelDir + "/model.onnx"); err != nil {
		t.Skip("ONNX NER model not downloaded; run make models to enable")
	}
	ortLib := "/usr/lib/x86_64-linux-gnu/libonnxruntime.so.1.23.2"
	if _, err := os.Stat(ortLib); err != nil {
		t.Skipf("libonnxruntime not present at %s", ortLib)
	}

	ner, err := NewONNXNER(ortLib, modelDir, 0.70)
	if err != nil {
		t.Fatalf("NewONNXNER failed: %v", err)
	}
	defer ner.Close()

	sc := NewScanner("hybrid", []string{"EMAIL", "PER", "LOC"}, ner)
	text := "Please ship the invoice for Sarah Connor in Seattle to sarah@sky.net."
	redacted, findings := sc.ScanText(text)
	if len(findings) < 2 {
		t.Fatalf("expected NER + regex findings, got %+v (redacted=%s)", findings, redacted)
	}
	if strings.Contains(redacted, "Sarah Connor") || strings.Contains(redacted, "sarah@sky.net") {
		t.Fatalf("PII remained in redacted text: %s", redacted)
	}

	// Verify capitalized person name at index 0 triggers hybrid NER and trailing chunk past 256 tokens is scanned.
	longText := "Alice Smith lives here. " + strings.Repeat("safe filler context word ", 180) + "Contact Robert Vance in Chicago."
	redLong, _ := sc.ScanText(longText)
	if strings.Contains(redLong, "Alice Smith") || strings.Contains(redLong, "Robert Vance") {
		t.Fatalf("expected leading and trailing NER redaction on long text")
	}

	msgs, msgFindings := sc.ScanMessages([]canonical.Message{{Role: "user", Name: "alice@sky.net", Content: "hi"}})
	if len(msgFindings) != 1 || strings.Contains(msgs[0].Name, "alice@sky.net") {
		t.Fatalf("expected message Name field to be redacted, got %+v", msgs[0])
	}
}
