package gateway

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"stocker/backend/pkg/database"
	"stocker/backend/pkg/serviceauth"
)

const (
	sessionTTL     = 30 * 24 * time.Hour // 登录有效期 30 天
	minNameLen     = 2
	maxNameLen     = 32
	minPasswordLen = 6
	bcryptCost     = bcrypt.DefaultCost
	cookieName     = "stocker_session"
)

// 网关独占会话的签发与撤销。
type authDeps struct {
	db     *gorm.DB
	secure bool
	log    *slog.Logger
}

// isUniqueViolation 判断是否数据库唯一约束冲突（用户名重复）。
// 其余错误一律按服务端异常处理并记录日志，避免误报"用户名已被占用"。
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// ---------- 凭证校验 ----------

// validateCredentials 注册输入校验：用户名 2~32 字符（字母/数字/下划线/中文），
// 密码 ≥ 6 字符。返回规范化错误信息（可直接返回给前端）。
func validateCredentials(name, password string) error {
	name = strings.TrimSpace(name)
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
	if utf8.RuneCountInString(strings.TrimSpace(password)) < minPasswordLen {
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

// 注册和首次会话在同一事务内提交。
func (a authDeps) handleRegister(c *gin.Context) {
	var req authRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeAuthErr(c, 400, "请求格式错误")
		return
	}
	u := database.User{Name: strings.TrimSpace(req.Username)}
	if err := validateCredentials(u.Name, req.Password); err != nil {
		writeAuthErr(c, 400, err.Error())
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcryptCost)
	if err != nil {
		writeAuthErr(c, 400, "密码过长")
		return
	}
	u.PasswordHash = string(hash)
	a.startSession(c, &u, true)
}

func (a authDeps) handleLogin(c *gin.Context) {
	var req authRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeAuthErr(c, 400, "请求格式错误")
		return
	}
	var u database.User
	err := a.db.WithContext(c.Request.Context()).Where("name = ?", strings.TrimSpace(req.Username)).First(&u).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		a.dbError(c, err)
		return
	}
	hash := u.PasswordHash
	if hash == "" {
		hash = "$2a$10$7EqJtq98hPqEX7fNZaFWoOhi5B0G1r/1Bl7Q8jqOeUvkn7kBs3O4K"
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)) != nil || u.PasswordHash == "" {
		writeAuthErr(c, 401, "用户名或密码错误")
		return
	}
	a.startSession(c, &u, false)
}

func sessionDigest(value string) []byte {
	digest := sha256.Sum256([]byte(value))
	return digest[:]
}

func (a authDeps) dbError(c *gin.Context, err error) {
	a.log.Error("账号服务数据库操作失败", "error", err)
	c.AbortWithStatusJSON(503, gin.H{"message": "账号服务暂时不可用，请重试"})
}

func (a authDeps) cookie(c *gin.Context, value string, expires time.Time, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{Name: cookieName, Value: value, Path: "/", HttpOnly: true,
		Secure: a.secure || c.Request.TLS != nil, SameSite: http.SameSiteLaxMode, MaxAge: maxAge, Expires: expires})
}

func (a authDeps) startSession(c *gin.Context, u *database.User, register bool) {
	var key [32]byte
	rand.Read(key[:])
	value := base64.RawURLEncoding.EncodeToString(key[:])
	expiry := time.Now().Add(sessionTTL)
	status := http.StatusOK
	err := a.db.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		if register {
			status = http.StatusCreated
			if err := tx.Create(u).Error; err != nil {
				return err
			}
		}
		if err := tx.Exec("DELETE FROM sessions WHERE expires_at <= now()").Error; err != nil {
			return err
		}
		if old, err := c.Cookie(cookieName); err == nil {
			if err := tx.Exec("DELETE FROM sessions WHERE digest = ?", sessionDigest(old)).Error; err != nil {
				return err
			}
		}
		return tx.Table("sessions").Create(map[string]any{"digest": sessionDigest(value), "user_id": u.ID, "expires_at": expiry}).Error
	})
	if err != nil {
		if register && isUniqueViolation(err) {
			writeAuthErr(c, 409, "用户名已被占用")
			return
		}
		a.dbError(c, err)
		return
	}
	a.cookie(c, value, expiry, int(sessionTTL.Seconds()))
	c.JSON(status, gin.H{"user_id": u.ID, "username": u.Name})
}

func (a authDeps) requireSession(c *gin.Context) {
	value, err := c.Cookie(cookieName)
	if err == nil && len(value) == 43 {
		var u database.User
		result := a.db.WithContext(c.Request.Context()).Table("sessions").Select("users.id, users.name").
			Joins("JOIN users ON users.id = sessions.user_id").Where("digest = ? AND expires_at > now()", sessionDigest(value)).Take(&u)
		if result.Error == nil {
			c.Set(ctxUserID, u.ID)
			c.Set("username", u.Name)
			c.Request = c.Request.WithContext(serviceauth.WithUser(c.Request.Context(), u.ID))
			c.Next()
			return
		}
		if !errors.Is(result.Error, gorm.ErrRecordNotFound) {
			a.dbError(c, result.Error)
			return
		}
	}
	c.AbortWithStatusJSON(401, gin.H{"message": "请登录 Stocker"})
}

func (a authDeps) handleLogout(c *gin.Context) {
	value, _ := c.Cookie(cookieName)
	if err := a.db.WithContext(c.Request.Context()).Exec("DELETE FROM sessions WHERE digest = ?", sessionDigest(value)).Error; err != nil {
		a.dbError(c, err)
		return
	}
	a.cookie(c, "", time.Unix(1, 0), -1)
	c.Status(http.StatusNoContent)
}
