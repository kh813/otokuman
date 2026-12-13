package auth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"otokuman/internal/clock"
	"otokuman/internal/config"
)

func b64url(b []byte) string {
	return base64.RawURLEncoding.EncodeToString(b)
}

func makeRSAToken(t *testing.T, priv *rsa.PrivateKey, alg, kid string, claims map[string]any) string {
	t.Helper()
	hdrJSON, _ := json.Marshal(map[string]any{"alg": alg, "kid": kid, "typ": "JWT"})
	payJSON, _ := json.Marshal(claims)
	signingInput := b64url(hdrJSON) + "." + b64url(payJSON)

	h := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, h[:])
	if err != nil {
		t.Fatal(err)
	}
	return signingInput + "." + b64url(sig)
}

func makeECDSAToken(t *testing.T, priv *ecdsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	hdrJSON, _ := json.Marshal(map[string]any{"alg": "ES256", "kid": kid, "typ": "JWT"})
	payJSON, _ := json.Marshal(claims)
	signingInput := b64url(hdrJSON) + "." + b64url(payJSON)

	h := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, priv, h[:])
	if err != nil {
		t.Fatal(err)
	}
	keyBytes := (priv.Curve.Params().BitSize + 7) / 8
	sig := make([]byte, 2*keyBytes)
	r.FillBytes(sig[:keyBytes])
	s.FillBytes(sig[keyBytes:])
	return signingInput + "." + b64url(sig)
}

func rsaToJWK(kid string, pub *rsa.PublicKey) jwkKey {
	eb := big.NewInt(int64(pub.E)).Bytes()
	return jwkKey{
		Kid: kid,
		Kty: "RSA",
		Alg: "RS256",
		Use: "sig",
		N:   b64url(pub.N.Bytes()),
		E:   b64url(eb),
	}
}

func ecToJWK(kid string, pub *ecdsa.PublicKey) jwkKey {
	raw, err := pub.Bytes()
	if err != nil || len(raw) < 1 || raw[0] != 0x04 {
		panic("unexpected EC public key encoding")
	}
	coordLen := (len(raw) - 1) / 2
	xb := raw[1 : 1+coordLen]
	yb := raw[1+coordLen:]
	return jwkKey{
		Kid: kid,
		Kty: "EC",
		Crv: "P-256",
		Alg: "ES256",
		Use: "sig",
		X:   b64url(xb),
		Y:   b64url(yb),
	}
}

func TestVerifierJWKSAndClaims(t *testing.T) {
	rsa1, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rsa2, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ec1, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	var fetchCount atomic.Int32
	var includeKey2 atomic.Bool

	jwksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetchCount.Add(1)
		keys := []jwkKey{
			rsaToJWK("kid-1", &rsa1.PublicKey),
			ecToJWK("kid-ec", &ec1.PublicKey),
		}
		if includeKey2.Load() {
			keys = append(keys, rsaToJWK("kid-2", &rsa2.PublicKey))
		}
		_ = json.NewEncoder(w).Encode(jwksResponse{Keys: keys})
	}))
	defer jwksSrv.Close()

	now := time.Date(2026, 12, 13, 12, 0, 0, 0, clock.JST())
	fc := clock.NewFixed(now)

	verifier := NewVerifier(config.AuthConfig{
		Mode:          "cf_access",
		TeamDomain:    "myteam.cloudflareaccess.com",
		Audience:      "aud-12345",
		AllowedEmails: []string{"owner@example.com"},
	}, WithJWKSURL(jwksSrv.URL), WithClock(fc))

	ctx := context.Background()
	baseClaims := func() map[string]any {
		return map[string]any{
			"iss":            "https://myteam.cloudflareaccess.com",
			"aud":            []string{"aud-12345"},
			"sub":            "user-1",
			"email":          "owner@example.com",
			"email_verified": true,
			"iat":            now.Unix() - 60,
			"nbf":            now.Unix() - 60,
			"exp":            now.Unix() + 600,
		}
	}

	// 1. Valid RS256 token fetches JWKS once and succeeds
	tok := makeRSAToken(t, rsa1, "RS256", "kid-1", baseClaims())
	claims, err := verifier.Verify(ctx, tok)
	if err != nil {
		t.Fatalf("valid token failed: %v", err)
	}
	if claims.Email != "owner@example.com" {
		t.Fatalf("unexpected email: %q", claims.Email)
	}
	if fetchCount.Load() != 1 {
		t.Fatalf("fetchCount = %d, want 1", fetchCount.Load())
	}

	// 2. Second verification uses cache (no extra JWKS fetch)
	if _, err := verifier.Verify(ctx, tok); err != nil {
		t.Fatalf("cached verify failed: %v", err)
	}
	if fetchCount.Load() != 1 {
		t.Fatalf("expected cache hit; fetchCount = %d", fetchCount.Load())
	}

	// 3. Valid ES256 token works
	ecTok := makeECDSAToken(t, ec1, "kid-ec", baseClaims())
	if _, err := verifier.Verify(ctx, ecTok); err != nil {
		t.Fatalf("valid ES256 token failed: %v", err)
	}

	// 4. Unknown kid triggers refetch and succeeds after rotation
	includeKey2.Store(true)
	tok2 := makeRSAToken(t, rsa2, "RS256", "kid-2", baseClaims())
	if _, err := verifier.Verify(ctx, tok2); err != nil {
		t.Fatalf("rotated kid-2 failed: %v", err)
	}
	if fetchCount.Load() != 2 {
		t.Fatalf("expected JWKS refetch on unknown kid; fetchCount = %d", fetchCount.Load())
	}

	// 5. Reject tampered signature
	tampered := tok[:len(tok)-3] + "AAA"
	if _, err := verifier.Verify(ctx, tampered); err == nil {
		t.Fatal("expected error for tampered signature")
	}

	// 6. Reject alg=none
	noneHdr, _ := json.Marshal(map[string]any{"alg": "none", "kid": "kid-1"})
	pay, _ := json.Marshal(baseClaims())
	noneTok := b64url(noneHdr) + "." + b64url(pay) + "."
	if _, err := verifier.Verify(ctx, noneTok); err == nil {
		t.Fatal("expected error for alg=none")
	}

	// 7. Reject wrong issuer
	badIss := baseClaims()
	badIss["iss"] = "https://evil.cloudflareaccess.com"
	if _, err := verifier.Verify(ctx, makeRSAToken(t, rsa1, "RS256", "kid-1", badIss)); err == nil {
		t.Fatal("expected error for wrong iss")
	}

	// 8. Reject wrong aud
	badAud := baseClaims()
	badAud["aud"] = []string{"other-aud"}
	if _, err := verifier.Verify(ctx, makeRSAToken(t, rsa1, "RS256", "kid-1", badAud)); err == nil {
		t.Fatal("expected error for wrong aud")
	}

	// 9. Reject expired exp
	expired := baseClaims()
	expired["exp"] = now.Unix() - 120
	if _, err := verifier.Verify(ctx, makeRSAToken(t, rsa1, "RS256", "kid-1", expired)); err == nil {
		t.Fatal("expected error for expired token")
	}

	// 10. Reject future nbf
	futureNbf := baseClaims()
	futureNbf["nbf"] = now.Unix() + 120
	if _, err := verifier.Verify(ctx, makeRSAToken(t, rsa1, "RS256", "kid-1", futureNbf)); err == nil {
		t.Fatal("expected error for future nbf")
	}

	// 11. Reject unauthorized email
	badEmail := baseClaims()
	badEmail["email"] = "intruder@example.com"
	if _, err := verifier.Verify(ctx, makeRSAToken(t, rsa1, "RS256", "kid-1", badEmail)); err == nil {
		t.Fatal("expected error for disallowed email")
	}

	// 12. Reject unverified email
	unverified := baseClaims()
	unverified["email_verified"] = false
	if _, err := verifier.Verify(ctx, makeRSAToken(t, rsa1, "RS256", "kid-1", unverified)); err == nil {
		t.Fatal("expected error for email_verified=false")
	}
}
