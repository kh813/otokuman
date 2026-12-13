package auth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"otokuman/internal/clock"
	"otokuman/internal/config"
)

const (
	HeaderAccessJWT  = "Cf-Access-Jwt-Assertion"
	CookieAccessJWT  = "CF_Authorization"
	clockSkewSeconds = 30
)

var (
	ErrMissingToken = errors.New("認証トークンがありません")
	ErrInvalidToken = errors.New("認証トークンが不正です")
	ErrUnauthorized = errors.New("アクセス権限がありません")
)

type Claims struct {
	Issuer        string   `json:"iss"`
	Subject       string   `json:"sub"`
	Audience      Audience `json:"aud"`
	ExpiresAt     int64    `json:"exp"`
	NotBefore     int64    `json:"nbf"`
	IssuedAt      int64    `json:"iat"`
	Email         string   `json:"email"`
	EmailVerified *bool    `json:"email_verified,omitempty"`
}

// Audience handles JWT aud claim being either a JSON string or array of strings.
type Audience []string

func (a *Audience) UnmarshalJSON(data []byte) error {
	var single string
	if err := json.Unmarshal(data, &single); err == nil {
		*a = Audience{single}
		return nil
	}
	var multi []string
	if err := json.Unmarshal(data, &multi); err == nil {
		*a = Audience(multi)
		return nil
	}
	return fmt.Errorf("aud クレームの形式が不正です")
}

func (a Audience) Contains(target string) bool {
	for _, s := range a {
		if s == target {
			return true
		}
	}
	return false
}

type jwtHeader struct {
	Alg string `json:"alg"`
	Kid string `json:"kid"`
	Typ string `json:"typ"`
}

type jwksResponse struct {
	Keys []jwkKey `json:"keys"`
}

type jwkKey struct {
	Kid string `json:"kid"`
	Kty string `json:"kty"`
	Alg string `json:"alg"`
	Use string `json:"use"`
	// RSA
	N string `json:"n"`
	E string `json:"e"`
	// EC
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// Verifier verifies Cloudflare Access JWTs against cached JWKS keys.
type Verifier struct {
	mode          string
	issuer        string
	audience      string
	jwksURL       string
	allowedEmails map[string]struct{}
	clk           clock.Clock
	httpClient    *http.Client

	mu        sync.RWMutex
	keys      map[string]crypto.PublicKey
	lastFetch time.Time
}

type VerifierOption func(*Verifier)

func WithJWKSURL(u string) VerifierOption {
	return func(v *Verifier) { v.jwksURL = u }
}

func WithHTTPClient(c *http.Client) VerifierOption {
	return func(v *Verifier) { v.httpClient = c }
}

func WithClock(clk clock.Clock) VerifierOption {
	return func(v *Verifier) { v.clk = clk }
}

func NewVerifier(cfg config.AuthConfig, opts ...VerifierOption) *Verifier {
	domain := strings.TrimSpace(cfg.TeamDomain)
	domain = strings.TrimPrefix(domain, "https://")
	domain = strings.TrimPrefix(domain, "http://")
	domain = strings.TrimRight(domain, "/")

	allowed := make(map[string]struct{}, len(cfg.AllowedEmails))
	for _, em := range cfg.AllowedEmails {
		e := strings.ToLower(strings.TrimSpace(em))
		if e != "" {
			allowed[e] = struct{}{}
		}
	}

	v := &Verifier{
		mode:          cfg.Mode,
		issuer:        "https://" + domain,
		audience:      strings.TrimSpace(cfg.Audience),
		jwksURL:       "https://" + domain + "/cdn-cgi/access/certs",
		allowedEmails: allowed,
		clk:           clock.NewReal(),
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		keys: make(map[string]crypto.PublicKey),
	}
	for _, o := range opts {
		o(v)
	}
	return v
}

func (v *Verifier) Mode() string {
	return v.mode
}

// ExtractToken extracts the Cloudflare Access JWT from header or cookie.
func ExtractToken(r *http.Request) string {
	if tok := strings.TrimSpace(r.Header.Get(HeaderAccessJWT)); tok != "" {
		return tok
	}
	if c, err := r.Cookie(CookieAccessJWT); err == nil && strings.TrimSpace(c.Value) != "" {
		return strings.TrimSpace(c.Value)
	}
	return ""
}

// Verify validates the JWT signature and claims.
func (v *Verifier) Verify(ctx context.Context, rawToken string) (*Claims, error) {
	if v.mode == "none" {
		return &Claims{Subject: "dev-local", Email: "dev@localhost"}, nil
	}
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return nil, ErrMissingToken
	}

	parts := strings.Split(rawToken, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("%w: セグメント数が不正です", ErrInvalidToken)
	}

	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, fmt.Errorf("%w: ヘッダのデコードに失敗しました", ErrInvalidToken)
	}
	var hdr jwtHeader
	if err := json.Unmarshal(headerBytes, &hdr); err != nil {
		return nil, fmt.Errorf("%w: ヘッダの解析に失敗しました", ErrInvalidToken)
	}
	if !isAllowedAlg(hdr.Alg) {
		return nil, fmt.Errorf("%w: 許可されていない署名アルゴリズムです (%s)", ErrInvalidToken, hdr.Alg)
	}
	if strings.TrimSpace(hdr.Kid) == "" {
		return nil, fmt.Errorf("%w: kid がありません", ErrInvalidToken)
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("%w: ペイロードのデコードに失敗しました", ErrInvalidToken)
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, fmt.Errorf("%w: 署名のデコードに失敗しました", ErrInvalidToken)
	}

	pubKey, err := v.getKey(ctx, hdr.Kid)
	if err != nil {
		return nil, fmt.Errorf("%w: 検証鍵の取得に失敗しました", ErrInvalidToken)
	}

	signingInput := []byte(parts[0] + "." + parts[1])
	if err := verifySignature(hdr.Alg, pubKey, signingInput, sigBytes); err != nil {
		return nil, fmt.Errorf("%w: 署名検証に失敗しました", ErrInvalidToken)
	}

	var claims Claims
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return nil, fmt.Errorf("%w: クレームの解析に失敗しました", ErrInvalidToken)
	}

	if err := v.validateClaims(&claims); err != nil {
		return nil, err
	}
	return &claims, nil
}

func (v *Verifier) validateClaims(c *Claims) error {
	nowUnix := v.clk.Now().Unix()

	if c.Issuer != v.issuer {
		return fmt.Errorf("%w: iss が一致しません", ErrInvalidToken)
	}
	if v.audience == "" || !c.Audience.Contains(v.audience) {
		return fmt.Errorf("%w: aud が一致しません", ErrInvalidToken)
	}
	if c.ExpiresAt == 0 || nowUnix > c.ExpiresAt+clockSkewSeconds {
		return fmt.Errorf("%w: トークンの有効期限が切れています", ErrInvalidToken)
	}
	if c.NotBefore != 0 && nowUnix+clockSkewSeconds < c.NotBefore {
		return fmt.Errorf("%w: トークンはまだ有効ではありません", ErrInvalidToken)
	}
	if c.EmailVerified != nil && !*c.EmailVerified {
		return fmt.Errorf("%w: メールアドレスが未確認です", ErrUnauthorized)
	}
	if len(v.allowedEmails) > 0 {
		em := strings.ToLower(strings.TrimSpace(c.Email))
		if _, ok := v.allowedEmails[em]; !ok {
			return fmt.Errorf("%w: 許可されていないメールアドレスです", ErrUnauthorized)
		}
	}
	return nil
}

func (v *Verifier) getKey(ctx context.Context, kid string) (crypto.PublicKey, error) {
	v.mu.RLock()
	k, ok := v.keys[kid]
	v.mu.RUnlock()
	if ok {
		return k, nil
	}

	// Unknown kid: refetch JWKS (spec section 9: cache keys, refetch only on unknown kid).
	if err := v.refreshJWKS(ctx); err != nil {
		return nil, err
	}

	v.mu.RLock()
	k, ok = v.keys[kid]
	v.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("未知の kid です")
	}
	return k, nil
}

func (v *Verifier) refreshJWKS(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.jwksURL, nil)
	if err != nil {
		return err
	}
	resp, err := v.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("JWKS 取得エラー: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}

	var jwks jwksResponse
	if err := json.Unmarshal(body, &jwks); err != nil {
		return err
	}

	parsed := make(map[string]crypto.PublicKey, len(jwks.Keys))
	for _, k := range jwks.Keys {
		if k.Kid == "" {
			continue
		}
		pub, err := parseJWK(k)
		if err != nil {
			continue
		}
		parsed[k.Kid] = pub
	}

	v.mu.Lock()
	v.keys = parsed
	v.lastFetch = v.clk.Now()
	v.mu.Unlock()
	return nil
}

func parseJWK(k jwkKey) (crypto.PublicKey, error) {
	switch k.Kty {
	case "RSA":
		nb, err := base64.RawURLEncoding.DecodeString(k.N)
		if err != nil {
			return nil, err
		}
		eb, err := base64.RawURLEncoding.DecodeString(k.E)
		if err != nil {
			return nil, err
		}
		e := 0
		for _, b := range eb {
			e = e<<8 | int(b)
		}
		if e < 3 {
			return nil, fmt.Errorf("invalid RSA exponent")
		}
		return &rsa.PublicKey{
			N: new(big.Int).SetBytes(nb),
			E: e,
		}, nil
	case "EC":
		var curve elliptic.Curve
		switch k.Crv {
		case "P-256":
			curve = elliptic.P256()
		case "P-384":
			curve = elliptic.P384()
		case "P-521":
			curve = elliptic.P521()
		default:
			return nil, fmt.Errorf("unsupported curve %s", k.Crv)
		}
		xb, err := base64.RawURLEncoding.DecodeString(k.X)
		if err != nil {
			return nil, err
		}
		yb, err := base64.RawURLEncoding.DecodeString(k.Y)
		if err != nil {
			return nil, err
		}
		keyBytes := (curve.Params().BitSize + 7) / 8
		if len(xb) > keyBytes || len(yb) > keyBytes {
			return nil, fmt.Errorf("invalid EC coordinate length")
		}
		uncompressed := make([]byte, 1+2*keyBytes)
		uncompressed[0] = 0x04
		copy(uncompressed[1+keyBytes-len(xb):1+keyBytes], xb)
		copy(uncompressed[1+2*keyBytes-len(yb):], yb)
		return ecdsa.ParseUncompressedPublicKey(curve, uncompressed)
	default:
		return nil, fmt.Errorf("unsupported kty %s", k.Kty)
	}
}

func isAllowedAlg(alg string) bool {
	switch alg {
	case "RS256", "RS384", "RS512", "ES256", "ES384", "ES512":
		return true
	default:
		return false
	}
}

func verifySignature(alg string, pub crypto.PublicKey, signingInput, sig []byte) error {
	var h hash.Hash
	var ch crypto.Hash
	switch alg {
	case "RS256", "ES256":
		h = sha256.New()
		ch = crypto.SHA256
	case "RS384", "ES384":
		h = sha512.New384()
		ch = crypto.SHA384
	case "RS512", "ES512":
		h = sha512.New()
		ch = crypto.SHA512
	default:
		return fmt.Errorf("unsupported alg")
	}
	_, _ = h.Write(signingInput)
	digest := h.Sum(nil)

	switch alg[:2] {
	case "RS":
		rsaPub, ok := pub.(*rsa.PublicKey)
		if !ok {
			return fmt.Errorf("key type mismatch")
		}
		return rsa.VerifyPKCS1v15(rsaPub, ch, digest, sig)
	case "ES":
		ecPub, ok := pub.(*ecdsa.PublicKey)
		if !ok {
			return fmt.Errorf("key type mismatch")
		}
		keyBytes := (ecPub.Curve.Params().BitSize + 7) / 8
		if len(sig) != 2*keyBytes {
			return fmt.Errorf("invalid ecdsa signature length")
		}
		r := new(big.Int).SetBytes(sig[:keyBytes])
		s := new(big.Int).SetBytes(sig[keyBytes:])
		if !ecdsa.Verify(ecPub, digest, r, s) {
			return fmt.Errorf("ecdsa verification failed")
		}
		return nil
	default:
		return fmt.Errorf("unsupported alg")
	}
}
