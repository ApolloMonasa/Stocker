package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"stocker/backend/pkg/database"
)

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

func TestSessionRoutes(t *testing.T) {
	dsn := os.Getenv("STOCKER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("需要 PostgreSQL 验收库")
	}
	log := slog.Default()
	db, err := database.Open(context.Background(), log, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Migrate(context.Background(), log, db); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	router := NewRouter(log, nil, tx, nil, "", true)
	call := func(method, path, body string, cookie *http.Cookie, origin string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "https://stocker.test/api/v1"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		return w
	}
	name := fmt.Sprintf("session_%d", time.Now().UnixNano())
	credentials := fmt.Sprintf(`{"username":%q,"password":"local-test-pass"}`, name)
	for _, path := range []string{"/auth/me", "/recommendations", "/stocks/600519", "/backtest", "/strategies", "/runs", "/setup"} {
		call("GET", path, "", nil, "", 401)
	}
	for _, path := range []string{"/admin/run-strategy", "/admin/track", "/admin/sync", "/portfolio/optimize", "/admin/initialize", "/admin/tushare"} {
		call("POST", path, "", nil, "", 401)
	}
	call("POST", "/auth/register", credentials, nil, "https://untrusted.test", 403)
	first := call("POST", "/auth/register", credentials, nil, "https://stocker.test", 201)
	var u struct {
		ID int64 `json:"user_id"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &u); err != nil || u.ID <= 1 {
		t.Fatal("注册身份异常", err)
	}
	readCookie := func(w *httptest.ResponseRecorder) *http.Cookie {
		t.Helper()
		cs := w.Result().Cookies()
		if len(cs) != 1 || !cs[0].HttpOnly || !cs[0].Secure || cs[0].SameSite != http.SameSiteLaxMode || cs[0].MaxAge != 2592000 || time.Until(cs[0].Expires) < sessionTTL-5*time.Second {
			t.Fatal("会话 Cookie 属性异常")
		}
		return cs[0]
	}
	a := readCookie(first)
	for _, path := range []string{"/admin/initialize", "/admin/tushare"} {
		call("POST", path, "{}", a, "https://untrusted.test", 403)
	}
	b := readCookie(call("POST", "/auth/login", credentials, nil, "", 200))
	call("GET", "/auth/me", "", a, "", 200)
	call("POST", "/auth/logout", "{}", a, "https://untrusted.test", 403)
	call("GET", "/meta", "", a, "", 200)
	call("POST", "/auth/logout", "{}", a, "", 204)
	call("GET", "/meta", "", a, "", 401)
	call("GET", "/meta", "", b, "", 200)
	if err := tx.Exec("UPDATE sessions SET expires_at = now() WHERE user_id = ?", u.ID).Error; err != nil {
		t.Fatal(err)
	}
	call("GET", "/meta", "", b, "", 401)
	c := readCookie(call("POST", "/auth/login", credentials, nil, "", 200))
	call("GET", "/meta", "", c, "", 200)
}
