package tlsutil

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"otokuman/internal/config"
	"otokuman/internal/paths"
)

// CertInfo describes the active TLS certificate configuration and metadata.
type CertInfo struct {
	Enabled      bool     `json:"enabled"`
	Mode         string   `json:"mode"` // "disabled" | "self_signed" | "custom"
	IsSelfSigned bool     `json:"is_self_signed"`
	CertFile     string   `json:"cert_file"`
	KeyFile      string   `json:"key_file"`
	Subject      string   `json:"subject,omitempty"`
	NotAfter     string   `json:"not_after,omitempty"`
	DNSNames     []string `json:"dns_names,omitempty"`
	IPAddresses  []string `json:"ip_addresses,omitempty"`
	Exists       bool     `json:"exists"`
}

// ResolveCertPaths returns the resolved certificate and key file paths and whether
// a custom user-supplied certificate is configured.
func ResolveCertPaths(layout paths.Layout, cfg config.TLSConfig) (certPath, keyPath string, isCustom bool) {
	cf := strings.TrimSpace(cfg.CertFile)
	kf := strings.TrimSpace(cfg.KeyFile)
	if cf != "" || kf != "" {
		if cf != "" && !filepath.IsAbs(cf) {
			cf = filepath.Join(layout.DataDir, cf)
		}
		if kf != "" && !filepath.IsAbs(kf) {
			kf = filepath.Join(layout.DataDir, kf)
		}
		return cf, kf, true
	}
	return layout.SelfSignedCertFile(), layout.SelfSignedKeyFile(), false
}

// EnsureOrLoad prepares a tls.Config for HTTPS serving.
// If custom cert_file/key_file are configured, it loads and validates them.
// Otherwise, it reuses an existing valid self-signed certificate under DATA_DIR/certs/
// or automatically generates a new ECDSA P-256 self-signed certificate covering localhost and local LAN IPs.
func EnsureOrLoad(layout paths.Layout, cfg config.TLSConfig) (*tls.Config, CertInfo, error) {
	if !cfg.Enabled {
		return nil, CertInfo{Enabled: false, Mode: "disabled"}, nil
	}

	certPath, keyPath, isCustom := ResolveCertPaths(layout, cfg)
	if isCustom {
		if certPath == "" || keyPath == "" {
			return nil, CertInfo{}, fmt.Errorf("カスタム SSL 証明書は cert_file と key_file の両方を指定してください")
		}
		return loadTLSConfig(certPath, keyPath, false)
	}

	// Self-signed mode: reuse existing certificate if valid and not expiring within 30 days.
	if tlsCfg, info, err := loadTLSConfig(certPath, keyPath, true); err == nil {
		if exp, perr := time.Parse(time.RFC3339, info.NotAfter); perr == nil && time.Until(exp) > 30*24*time.Hour {
			return tlsCfg, info, nil
		}
	}

	if err := generateSelfSignedCert(certPath, keyPath); err != nil {
		return nil, CertInfo{}, fmt.Errorf("自己署名 SSL 証明書の自動生成に失敗しました: %w", err)
	}
	return loadTLSConfig(certPath, keyPath, true)
}

// RegenerateSelfSigned forces regeneration of the self-signed certificate (e.g. after LAN IP changes).
func RegenerateSelfSigned(layout paths.Layout) (CertInfo, error) {
	certPath := layout.SelfSignedCertFile()
	keyPath := layout.SelfSignedKeyFile()
	if err := generateSelfSignedCert(certPath, keyPath); err != nil {
		return CertInfo{}, err
	}
	_, info, err := loadTLSConfig(certPath, keyPath, true)
	return info, err
}

// Inspect returns metadata about the currently configured certificate without mutating disk.
func Inspect(layout paths.Layout, cfg config.TLSConfig) (CertInfo, error) {
	certPath, keyPath, isCustom := ResolveCertPaths(layout, cfg)
	mode := "disabled"
	if cfg.Enabled {
		if isCustom {
			mode = "custom"
		} else {
			mode = "self_signed"
		}
	}
	base := CertInfo{
		Enabled:      cfg.Enabled,
		Mode:         mode,
		IsSelfSigned: !isCustom,
		CertFile:     certPath,
		KeyFile:      keyPath,
	}
	if _, err := os.Stat(certPath); err != nil {
		if os.IsNotExist(err) {
			return base, nil
		}
		return base, err
	}
	if _, err := os.Stat(keyPath); err != nil {
		if os.IsNotExist(err) {
			return base, nil
		}
		return base, err
	}
	_, loaded, err := loadTLSConfig(certPath, keyPath, !isCustom)
	if err != nil {
		return base, err
	}
	loaded.Enabled = cfg.Enabled
	loaded.Mode = mode
	return loaded, nil
}

func loadTLSConfig(certPath, keyPath string, isSelfSigned bool) (*tls.Config, CertInfo, error) {
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return nil, CertInfo{}, fmt.Errorf("SSL 証明書/秘密鍵の読み込みに失敗しました (%s / %s): %w", certPath, keyPath, err)
	}
	info := CertInfo{
		Enabled:      true,
		Mode:         "custom",
		IsSelfSigned: isSelfSigned,
		CertFile:     certPath,
		KeyFile:      keyPath,
		Exists:       true,
	}
	if isSelfSigned {
		info.Mode = "self_signed"
	}
	if len(pair.Certificate) > 0 {
		if leaf, err := x509.ParseCertificate(pair.Certificate[0]); err == nil {
			info.Subject = leaf.Subject.CommonName
			info.NotAfter = leaf.NotAfter.UTC().Format(time.RFC3339)
			info.DNSNames = append([]string(nil), leaf.DNSNames...)
			for _, ip := range leaf.IPAddresses {
				info.IPAddresses = append(info.IPAddresses, ip.String())
			}
		}
	}
	tlsCfg := &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{pair},
	}
	return tlsCfg, info, nil
}

func generateSelfSignedCert(certPath, keyPath string) error {
	if err := os.MkdirAll(filepath.Dir(certPath), 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		return err
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}

	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return err
	}

	dnsNames := []string{"localhost"}
	if hn, err := os.Hostname(); err == nil {
		hn = strings.TrimSpace(hn)
		if hn != "" && !strings.EqualFold(hn, "localhost") {
			dnsNames = append(dnsNames, hn)
		}
	}

	ips := []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}
	seenIP := map[string]bool{"127.0.0.1": true, "::1": true}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok || ipNet.IP == nil {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() {
				continue
			}
			s := v4.String()
			if !seenIP[s] {
				seenIP[s] = true
				ips = append(ips, v4)
			}
		}
	}

	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "otokuman",
			Organization: []string{"otokuman local"},
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              dnsNames,
		IPAddresses:           ips,
	}

	derBytes, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return err
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return err
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	if err := writeFileAtomic(certPath, certPEM, 0o644); err != nil {
		return err
	}
	if err := writeFileAtomic(keyPath, keyPEM, 0o600); err != nil {
		return err
	}
	return nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(path)
		if err2 := os.Rename(tmp, path); err2 != nil {
			_ = os.Remove(tmp)
			return err2
		}
	}
	return nil
}
