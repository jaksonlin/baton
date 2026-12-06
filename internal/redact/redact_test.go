package redact

import (
	"strings"
	"testing"
)

func TestRedactSecrets(t *testing.T) {
	t.Parallel()
	input := strings.Join([]string{
		"OpenAI: sk-proj-abcdefghijklmnopqrstuvwxyz123456",
		"DeepSeek: sk-1234567890abcdefghijklmnop",
		"Google: AIzaSyDaGmWKa4JsXZ-HjGw7ISLn_3namBG",
		"GitHub: ghp_1234567890abcdefghijklmnopQRSTUV",
		"AWS: AKIAIOSFODNN7EXAMPLE",
		"Slack: xoxb-1234567890-1234567890123-abcdef",
		"Baton: bt_dev_0123456789abcdef0123456789abcdef",
		"JWT: eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U",
		"Header: Authorization: Bearer eyJhbGci_raw_secret_token_99999",
		"DB_PASSWORD=super_secret_password_123",
		"export MY_API_KEY=\"another-secret-val\"",
		"-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA...\n-----END RSA PRIVATE KEY-----",
	}, "\n")

	out := Text(input)
	for _, secret := range []string{
		"sk-proj-", "sk-123456", "AIzaSy", "ghp_1234", "AKIAIOSF",
		"xoxb-1234", "bt_dev_0123", "eyJhbGciOiJIUzI1NiJ9", "eyJhbGci_raw",
		"super_secret_password_123", "another-secret-val", "MIIEowIBAAKCAQEA",
	} {
		if strings.Contains(out, secret) {
			t.Fatalf("secret %q leaked in output:\n%s", secret, out)
		}
	}
	for _, marker := range []string{
		"[REDACTED_API_KEY]",
		"[REDACTED_GOOGLE_KEY]",
		"[REDACTED_GITHUB_TOKEN]",
		"[REDACTED_AWS_KEY]",
		"[REDACTED_SLACK_TOKEN]",
		"[REDACTED_BATON_TOKEN]",
		"[REDACTED_JWT]",
		"Bearer [REDACTED_BEARER]",
		"DB_PASSWORD=[REDACTED_SECRET]",
		"export MY_API_KEY=[REDACTED_SECRET]",
		"[REDACTED_PRIVATE_KEY]",
	} {
		if !strings.Contains(out, marker) {
			t.Fatalf("expected marker %q in output:\n%s", marker, out)
		}
	}
}

func TestPreserveOrdinaryTextAndTruncateRunes(t *testing.T) {
	t.Parallel()
	prose := "在 `e:\\baton\\internal\\rpc\\client.go` 中使用 X25519 + XChaCha20-Poly1305；task-1234567890abcdef 不是密钥，EMPTY_TOKEN=${TOKEN}"
	if got := Text(prose); got != prose {
		t.Fatalf("ordinary prose modified:\ngot:  %s\nwant: %s", got, prose)
	}

	zh := "跨设备记忆交接测试"
	if got := TruncateRunes(zh, 5); got != "跨设备记…" {
		t.Fatalf("unexpected truncated rune string: %q", got)
	}
}

func TestTextWithTerms(t *testing.T) {
	t.Parallel()
	in := "Pushing Kingdee-ERP notes to git.kingdee.internal and sk-proj-abcdefghijklmnopqrstuvwxyz123456 on KINGDEE.INTERNAL"
	got := TextWithTerms(in, []string{"", "kingdee.internal", "git.kingdee.internal", "kingdee-erp"})
	for _, forbidden := range []string{"Kingdee-ERP", "kingdee.internal", "KINGDEE.INTERNAL", "sk-proj-"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("custom/secret term %q survived redaction: %s", forbidden, got)
		}
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] placeholder in %q", got)
	}
}
