package gateway

import (
	"strings"
	"testing"
	"time"
)

func TestTokenRoundTrip(t *testing.T) {
	tok := issueToken(42, "secret-A", time.Hour)
	uid, err := parseToken(tok, "secret-A")
	if err != nil || uid != 42 {
		t.Fatalf("round trip = (%d, %v), want (42, nil)", uid, err)
	}
}

func TestTokenWrongSecret(t *testing.T) {
	tok := issueToken(42, "secret-A", time.Hour)
	if _, err := parseToken(tok, "secret-B"); err == nil {
		t.Fatal("wrong secret should reject token")
	}
}

func TestTokenTamper(t *testing.T) {
	tok := issueToken(42, "s", time.Hour)
	// 用合法格式的新 payload（"7|过期戳"）配原 token 的签名
	parts := strings.SplitN(tok, ".", 2)
	fake := issueToken(1, "s", time.Hour)
	if _, err := parseToken(strings.SplitN(fake, ".", 2)[0]+"."+parts[1], "s"); err == nil {
		t.Fatal("tampered payload must fail signature check")
	}
}

func TestTokenExpiry(t *testing.T) {
	tok := issueToken(7, "s", -time.Minute) // 已过期
	if _, err := parseToken(tok, "s"); err == nil {
		t.Fatal("expired token should be rejected")
	}
}

func TestTokenBadFormats(t *testing.T) {
	for _, tok := range []string{"", "abc", ".sig", "a.b.c", "!!.", "MTIzNA.?"} {
		if _, err := parseToken(tok, "s"); err == nil {
			t.Fatalf("bad token %q should fail", tok)
		}
	}
}

func TestValidateCredentials(t *testing.T) {
	ok := [][2]string{
		{"apollo", "secret6"}, {"user_01", "123456"},
		{"张三丰", "中英混排pass"}, {"Ab_9", "abcdef"},
	}
	for _, c := range ok {
		if err := validateCredentials(c[0], c[1]); err != nil {
			t.Fatalf("validate(%q) = %v, want nil", c[0], err)
		}
	}
	bad := [][3]string{ // name, password, 期望错误关键词
		{"a", "123456", "用户名"},
		{strings.Repeat("长", 33), "123456", "用户名"},
		{"bad name!", "123456", "用户名"},
		{"apollo", "12345", "密码"},
		{"apollo", strings.Repeat("x", 73), "密码"},
	}
	for _, c := range bad {
		err := validateCredentials(c[0], c[1])
		if err == nil || !strings.Contains(err.Error(), c[2]) {
			t.Fatalf("validate(%q, len(pwd)=%d) = %v, want contains %q", c[0], len(c[1]), err, c[2])
		}
	}
}
