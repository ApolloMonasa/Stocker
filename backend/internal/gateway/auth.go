// 账号体系：注册（写库）与登录（发 token），无验证码（课程设计口径）。
//
// token 为自研 HMAC-SHA256 签名串（不引入外部 JWT 依赖，与项目纯自研风格一致）：
//
//	base64url(userID|expiryUnix) . base64url(HMAC-SHA256(payload, secret))
//
// 网关中间件按 Authorization: Bearer <token> 解析出 user_id 注入请求上下文；
// 未携带或无效 token 时保持 v1 兼容行为（user_id=1 默认个人用户）。
package gateway

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"stocker/backend/pkg/database"
)

const (
	tokenTTL        = 30 * 24 * time.Hour // 登录有效期 30 天
	minNameLen      = 2
	maxNameLen      = 32
	minPasswordLen  = 6
	bcryptCost      = bcrypt.DefaultCost
	authTokenHeader = "Authorization"
)

// authDeps 账号接口依赖：DB、token 签名密钥与日志。
type authDeps struct {
	db     *gorm.DB
	secret string
	log    *slog.Logger
}

// isUniqueViolation 判断是否数据库唯一约束冲突（用户名重复）。
// 其余错误一律按服务端异常处理并记录日志，避免误报"用户名已被占用"。
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// ---------- token ----------

func sign(payload, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// issueToken 签发 userID 的过期时间戳 token。
func issueToken(userID int64, secret string, ttl time.Duration) string {
	payload := fmt.Sprintf("%d|%d", userID, time.Now().Add(ttl).Unix())
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + sign(payload, secret)
}

// parseToken 校验签名与有效期，返回 userID。
func parseToken(token, secret string) (int64, error) {
	dot := strings.IndexByte(token, '.')
	if dot <= 0 {
		return 0, errors.New("token: bad format")
	}
	raw, err := base64.RawURLEncoding.DecodeString(token[:dot])
	if err != nil {
		return 0, fmt.Errorf("token: bad payload: %w", err)
	}
	payload := string(raw)
	want := sign(payload, secret)
	got := token[dot+1:]
	if subtle.ConstantTimeCompare([]byte(want), []byte(got)) != 1 {
		return 0, errors.New("token: bad signature")
	}
	parts := strings.Split(payload, "|")
	if len(parts) != 2 {
		return 0, errors.New("token: bad payload")
	}
	uid, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || uid <= 0 {
		return 0, errors.New("token: bad uid")
	}
	expiry, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || time.Now().Unix() >= expiry {
		return 0, errors.New("token: expired")
	}
	return uid, nil
}

// ---------- 凭证校验 ----------

// validateCredentials 注册输入校验：用户名 2~32 字符（字母/数字/下划线/中文），
// 密码 ≥ 6 字符。返回规范化错误信息（可直接返回给前端）。
func validateCredentials(name, password string) error {
	name, password = strings.TrimSpace(name), strings.TrimSpace(password)
	n := utf8.RuneCountInString(name)
	if n < minNameLen || n > maxNameLen {
		return fmt.Errorf("用户名需 %d~%d 个字符", minNameLen, maxNameLen)
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
		case r >= 0x4e00 && r <= 0x9fa5: // 基本汉字
		default:
			return errors.New("用户名仅支持中英文、数字与下划线")
		}
	}
	if utf8.RuneCountInString(password) < minPasswordLen {
		return fmt.Errorf("密码至少 %d 个字符", minPasswordLen)
	}
	if len(password) > 72 { // bcrypt 输入上限
		return errors.New("密码过长（≤72 字节）")
	}
	return nil
}

// ---------- handlers ----------

type authRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func writeAuthErr(c *gin.Context, status int, msg string) {
	c.JSON(status, gin.H{"message": msg})
}

// handleRegister 注册即登录：校验 → 查重 → bcrypt 落库 → 发 token。
func (a authDeps) handleRegister(c *gin.Context) {
	var req authRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeAuthErr(c, http.StatusBadRequest, "请求格式错误")
		return
	}
	name := strings.TrimSpace(req.Username)
	if err := validateCredentials(name, req.Password); err != nil {
		writeAuthErr(c, http.StatusBadRequest, err.Error())
		return
	}
	var count int64
	if err := a.db.Model(&database.User{}).Where("name = ?", name).Count(&count).Error; err != nil {
		writeAuthErr(c, http.StatusInternalServerError, "数据库繁忙，请稍后重试")
		return
	}
	if count > 0 {
		writeAuthErr(c, http.StatusConflict, "用户名已被占用")
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcryptCost)
	if err != nil {
		writeAuthErr(c, http.StatusInternalServerError, "密码处理失败")
		return
	}
	u := database.User{Name: name, PasswordHash: string(hash)}
	if err := a.db.Create(&u).Error; err != nil {
		if isUniqueViolation(err) {
			writeAuthErr(c, http.StatusConflict, "用户名已被占用")
			return
		}
		a.log.Error("register: create user", "name", name, "error", err)
		writeAuthErr(c, http.StatusInternalServerError, "注册失败，请稍后重试")
		return
	}
	c.JSON(http.StatusCreated, gin.H{
		"user_id": u.ID, "username": u.Name,
		"token": issueToken(u.ID, a.secret, tokenTTL),
	})
}

// handleLogin 登录：查名 → bcrypt 比对 → 发 token。
// 用户不存在与密码错误返回同一提示（不泄露用户名是否注册）。
func (a authDeps) handleLogin(c *gin.Context) {
	var req authRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeAuthErr(c, http.StatusBadRequest, "请求格式错误")
		return
	}
	var u database.User
	err := a.db.Where("name = ?", strings.TrimSpace(req.Username)).First(&u).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || u.PasswordHash == "" {
		// 空口令用户不可登录；对未知用户名也做一次同等开销的比对，防时序侧信道
		_ = bcrypt.CompareHashAndPassword([]byte("$2a$10$7EqJtq98hPqEX7fNZaFWoOhi5B0G1r/1Bl7Q8jqOeUvkn7kBs3O4K"), []byte(req.Password))
		writeAuthErr(c, http.StatusUnauthorized, "用户名或密码错误")
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(req.Password)) != nil {
		writeAuthErr(c, http.StatusUnauthorized, "用户名或密码错误")
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"user_id": u.ID, "username": u.Name,
		"token": issueToken(u.ID, a.secret, tokenTTL),
	})
}

// handleMe 当前登录态（有效 token 返回用户，否则返回默认匿名用户）。
func (a authDeps) handleMe(c *gin.Context) {
	uid := userID(c)
	if uid <= 1 { // 未登录（兜底 user_id=1）
		c.JSON(http.StatusOK, gin.H{"user_id": 1, "username": "default", "authenticated": false})
		return
	}
	var u database.User
	if err := a.db.First(&u, uid).Error; err != nil {
		writeAuthErr(c, http.StatusInternalServerError, "数据库繁忙")
		return
	}
	c.JSON(http.StatusOK, gin.H{"user_id": u.ID, "username": u.Name, "authenticated": true})
}

// authMiddleware 可选鉴权：携带有效 Bearer token 则注入对应 user_id，
// 否则保持 user_id=1（v1 兼容：不登录也能用）。
func authMiddleware(secret string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set(ctxUserID, int64(1))
		h := c.GetHeader(authTokenHeader)
		if after, ok := strings.CutPrefix(h, "Bearer "); ok {
			after = strings.TrimSpace(after)
			if uid, err := parseToken(after, secret); err == nil {
				c.Set(ctxUserID, uid)
			}
		}
		c.Next()
	}
}
