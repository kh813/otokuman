package updater

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
)

// ParsePublicKey decodes either a raw base64 32-byte Ed25519 public key or a minisign public key string.
func ParsePublicKey(pubKeyStr string) (ed25519.PublicKey, error) {
	s := strings.TrimSpace(pubKeyStr)
	if s == "" {
		return nil, fmt.Errorf("更新検証用の公開鍵が埋め込まれていません")
	}
	// Support multi-line minisign .pub file format (take last non-comment line)
	lines := strings.Split(s, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		ln := strings.TrimSpace(lines[i])
		if ln != "" && !strings.HasPrefix(ln, "untrusted comment:") {
			s = ln
			break
		}
	}

	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("公開鍵の Base64 デコードに失敗しました: %w", err)
	}
	if len(raw) == ed25519.PublicKeySize {
		return ed25519.PublicKey(raw), nil
	}
	// Minisign public key format: 2-byte alg ("RW") + 8-byte key ID + 32-byte Ed25519 pubkey = 42 bytes
	if len(raw) == 42 && raw[0] == 'R' && raw[1] == 'W' {
		return ed25519.PublicKey(raw[10:42]), nil
	}
	return nil, fmt.Errorf("公開鍵のサイズが不正です (%d バイト)", len(raw))
}

// SignChecksums produces a standard Base64-encoded Ed25519 signature for checksumsBytes.
func SignChecksums(checksumsBytes []byte, priv ed25519.PrivateKey) []byte {
	sig := ed25519.Sign(priv, checksumsBytes)
	return []byte(base64.StdEncoding.EncodeToString(sig) + "\n")
}

// VerifyChecksumsSignature verifies checksums.txt against checksums.txt.sig using Ed25519 (raw base64 or minisign).
func VerifyChecksumsSignature(checksumsBytes, sigBytes []byte, pubKeyStr string) error {
	pub, err := ParsePublicKey(pubKeyStr)
	if err != nil {
		return err
	}

	trimmed := strings.TrimSpace(string(sigBytes))
	if trimmed == "" {
		return fmt.Errorf("署名ファイルが空です")
	}

	// Detect minisign 4-line format vs single-line raw base64 Ed25519 signature
	lines := strings.Split(trimmed, "\n")
	var sigLine string
	if len(lines) >= 2 && strings.HasPrefix(strings.TrimSpace(lines[0]), "untrusted comment:") {
		sigLine = strings.TrimSpace(lines[1])
	} else {
		sigLine = strings.TrimSpace(lines[0])
	}

	rawSig, err := base64.StdEncoding.DecodeString(sigLine)
	if err != nil {
		return fmt.Errorf("署名の Base64 デコードに失敗しました: %w", err)
	}

	// Case 1: Raw 64-byte Ed25519 signature
	if len(rawSig) == ed25519.SignatureSize {
		if !ed25519.Verify(pub, checksumsBytes, rawSig) {
			return fmt.Errorf("Ed25519 署名の検証に失敗しました（改ざんまたは鍵不一致）")
		}
		return nil
	}

	// Case 2: Minisign signature (2-byte alg + 8-byte key ID + 64-byte Ed25519 signature = 74 bytes)
	if len(rawSig) == 74 {
		alg := string(rawSig[0:2])
		sig := rawSig[10:74]
		switch alg {
		case "Ed": // legacy non-prehashed minisign
			if !ed25519.Verify(pub, checksumsBytes, sig) {
				return fmt.Errorf("minisign 署名の検証に失敗しました")
			}
			return nil
		default:
			return fmt.Errorf("未対応の minisign アルゴリズムです: %q (Ed25519 のみ対応)", alg)
		}
	}

	return fmt.Errorf("署名の形式・長さが不正です (%d バイト)", len(rawSig))
}

// ParseChecksums parses standard `sha256sum` formatted checksums.txt into filename -> lowercase hex sha256.
func ParseChecksums(checksumsBytes []byte) map[string]string {
	out := make(map[string]string)
	sc := bufio.NewScanner(bytes.NewReader(checksumsBytes))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		hash := strings.ToLower(fields[0])
		name := strings.TrimPrefix(fields[1], "*")
		name = strings.TrimPrefix(name, "./")
		if len(hash) == 64 {
			out[name] = hash
		}
	}
	return out
}

// VerifyFileSHA256 verifies a file on disk matches expectedHex SHA-256.
func VerifyFileSHA256(path, expectedHex string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("チェックサム検証対象のファイルを開けません: %w", err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	actual := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(actual, strings.TrimSpace(expectedHex)) {
		return fmt.Errorf("SHA-256 チェックサムが一致しません (expected=%s actual=%s)", expectedHex, actual)
	}
	return nil
}
