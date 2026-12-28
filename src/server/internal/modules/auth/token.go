package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"time"

	"github.com/kataras/jwt"

	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
)

type sessionVersions struct {
	Version       int64 `json:"ver"`
	TenantVersion int64 `json:"tver"`
	UserVersion   int64 `json:"uver"`
}

type claims struct {
	TokenID   string `json:"jti"`
	TenantID  uint64 `json:"tid,string"`
	UserID    uint64 `json:"sub,string"`
	SessionID string `json:"sid"`
	sessionVersions
	Platform      bool  `json:"padm"`
	Impersonation bool  `json:"imp"`
	Expires       int64 `json:"exp"`
	Issued        int64 `json:"iat"`
}

// Tokens 返回凭证及会话身份，代理令牌不返回刷新凭证。
type Tokens struct {
	Tenant       *tenantSummary `json:"tenant,omitempty"`
	AccessToken  string         `json:"accessToken"`
	RefreshToken string         `json:"refreshToken,omitempty"`
	CSRFToken    string         `json:"csrfToken,omitempty"`
	ExpiresAt    time.Time      `json:"expiresAt"`
	Principal    Principal      `json:"principal"`
}

func digest(token string) string {
	if token == "" {
		return ""
	}
	hash := sha256.Sum256([]byte(token))
	return hex.EncodeToString(hash[:])
}

func (s *Service) issue(p Principal, ver sessionVersions) (Tokens, error) {
	if s.cfg.JWTSecret == "" {
		return Tokens{}, apperr.ServiceUnavailable("", nil)
	}
	ttl := s.cfg.AccessTokenTTL
	if p.IsImpersonation {
		ttl = s.cfg.ImpersonationTTL
	}
	now := time.Now()
	exp := now.Add(ttl).Truncate(time.Second)
	data, err := jwt.Sign(jwt.HS256, []byte(s.cfg.JWTSecret), claims{
		TokenID: rand.Text(), TenantID: p.TenantID, UserID: p.UserID, SessionID: p.SessionID, sessionVersions: ver,
		Platform: p.IsPlatformAdmin, Impersonation: p.IsImpersonation, Expires: exp.Unix(), Issued: now.Unix(),
	})
	if err != nil {
		return Tokens{}, err
	}
	out := Tokens{AccessToken: string(data), ExpiresAt: exp, Principal: p}
	if !p.IsImpersonation {
		out.CSRFToken = rand.Text()
		// 使用随机数和认证加密隐藏租户与会话定位信息，避免伪造定位信息触发重放撤销。
		payload := binary.BigEndian.AppendUint64(nil, p.TenantID)
		payload = append(payload, p.SessionID...)
		payload = append(payload, newSID()...)
		out.RefreshToken = base64.RawURLEncoding.EncodeToString(s.box.Seal(nil, nil, payload, nil))
	}
	return out, nil
}

func refreshBox(secret string) cipher.AEAD {
	key := sha256.Sum256([]byte("refresh:" + secret))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		panic(err)
	}
	box, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		panic(err)
	}
	return box
}

func (s *Service) locator(raw string) (uint64, string, error) {
	b, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	if err == nil && base64.RawURLEncoding.EncodeToString(b) == raw {
		data, err := s.box.Open(nil, nil, b, nil)
		if err == nil && len(data) == 8+2*sessionLength {
			return binary.BigEndian.Uint64(data), string(data[8 : 8+sessionLength]), nil
		}
	}
	// 代理访问令牌不能作为刷新凭证。
	if c, err := s.verify(raw); err == nil && c.Impersonation {
		return 0, "", apperr.Forbidden("")
	}
	return 0, "", apperr.Unauthorized("")
}

const sessionLength = 32

func newSID() string {
	var id [24]byte
	rand.Read(id[:])
	return base64.RawURLEncoding.EncodeToString(id[:])
}

// 固定签名算法并强制检查过期时间，平台身份必须与零租户一致。
func (s *Service) verify(raw string) (claims, error) {
	c, _, err := jwt.VerifyAs[claims](jwt.HS256, []byte(s.cfg.JWTSecret), []byte(raw), jwt.RequireExpiry)
	if err != nil || s.cfg.JWTSecret == "" || c.UserID == 0 || len(c.SessionID) != sessionLength || c.Platform != (c.TenantID == 0) || c.Issued <= 0 || c.Expires <= time.Now().Unix() {
		return claims{}, apperr.Unauthorized("")
	}
	return c, nil
}
