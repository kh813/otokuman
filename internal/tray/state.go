package tray

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf16"

	"gopkg.in/yaml.v3"
)

// StatusState represents the live health of the local otokuman service.
type StatusState int

const (
	StateUnknown StatusState = iota
	StateRunning
	StateDegraded
	StateStopped
)

// String returns a concise Japanese label for the current state.
func (s StatusState) String() string {
	switch s {
	case StateRunning:
		return "稼働中"
	case StateDegraded:
		return "一部機能低下"
	case StateStopped:
		return "停止中"
	default:
		return "確認中"
	}
}

// RuntimeStatus captures the result of polling the local otokuman HTTP endpoints.
type RuntimeStatus struct {
	State     StatusState
	Version   string
	Port      string
	WebURL    string
	Ready     bool
	OCRReady  bool
	Header    string
	Tooltip   string
	LastError string
	CheckedAt time.Time
}

type partialConfig struct {
	Server struct {
		Listen    string `yaml:"listen"`
		PublicURL string `yaml:"public_url"`
		TLS       struct {
			Enabled bool `yaml:"enabled"`
		} `yaml:"tls"`
	} `yaml:"server"`
}

type healthzResponse struct {
	Status  string `json:"status"`
	Version string `json:"version"`
}

type readyzResponse struct {
	Status string `json:"status"`
	Ready  bool   `json:"ready"`
	OCR    struct {
		Ready bool `json:"ready"`
	} `json:"ocr"`
}

// ResolveLocalEndpoint reads config.yaml if present and returns the local loopback port
// and browser URL (http or https) to open. Never fails even if config.yaml is missing or unreadable.
func ResolveLocalEndpoint(cfgPath string) (port string, webURL string) {
	port = "8080"
	scheme := "http"
	if cfgPath != "" {
		if raw, err := os.ReadFile(cfgPath); err == nil {
			var pc partialConfig
			if yaml.Unmarshal(raw, &pc) == nil {
				if p := extractPort(pc.Server.Listen); p != "" {
					port = p
				}
				if pc.Server.TLS.Enabled {
					scheme = "https"
				}
			}
		}
	}
	return port, fmt.Sprintf("%s://127.0.0.1:%s", scheme, port)
}

func extractPort(listen string) string {
	s := strings.TrimSpace(listen)
	if s == "" {
		return ""
	}
	if _, p, err := net.SplitHostPort(s); err == nil && p != "" {
		return p
	}
	if strings.HasPrefix(s, ":") && len(s) > 1 {
		return strings.TrimPrefix(s, ":")
	}
	return ""
}

// PollStatus queries /healthz and /readyz on the local otokuman instance.
func PollStatus(ctx context.Context, client *http.Client, cfgPath string) RuntimeStatus {
	port, webURL := ResolveLocalEndpoint(cfgPath)
	st := RuntimeStatus{
		State:     StateStopped,
		Port:      port,
		WebURL:    webURL,
		CheckedAt: time.Now(),
	}
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Second}
		if strings.HasPrefix(webURL, "https://") {
			// Loopback-only status poll: allow auto-generated self-signed certs on 127.0.0.1.
			client.Transport = &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
			}
		}
	}

	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	hzReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, webURL+"/healthz", nil)
	if err != nil {
		st.LastError = err.Error()
		st.Header, st.Tooltip = formatStatusLabels(st)
		return st
	}
	hzResp, err := client.Do(hzReq)
	if err != nil {
		st.LastError = err.Error()
		st.Header, st.Tooltip = formatStatusLabels(st)
		return st
	}
	defer hzResp.Body.Close()

	if hzResp.StatusCode != http.StatusOK {
		st.LastError = fmt.Sprintf("HTTP %d", hzResp.StatusCode)
		st.Header, st.Tooltip = formatStatusLabels(st)
		return st
	}

	var hz healthzResponse
	_ = json.NewDecoder(hzResp.Body).Decode(&hz)
	st.Version = strings.TrimSpace(hz.Version)
	st.State = StateRunning
	st.Ready = true
	st.OCRReady = true

	// Optional readiness check to distinguish fully healthy vs degraded (e.g., OCR offline)
	rzReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, webURL+"/readyz", nil)
	if err == nil {
		if rzResp, err := client.Do(rzReq); err == nil {
			defer rzResp.Body.Close()
			var rz readyzResponse
			if json.NewDecoder(rzResp.Body).Decode(&rz) == nil {
				if rzResp.StatusCode != http.StatusOK || (strings.EqualFold(rz.Status, "degraded") || strings.EqualFold(rz.Status, "not_ready")) {
					st.State = StateDegraded
					st.Ready = rz.Ready
				}
				st.OCRReady = rz.OCR.Ready
			}
		}
	}

	st.Header, st.Tooltip = formatStatusLabels(st)
	return st
}

func formatStatusLabels(st RuntimeStatus) (header string, tooltip string) {
	verSuffix := ""
	if st.Version != "" {
		verSuffix = " " + st.Version
	}
	switch st.State {
	case StateRunning:
		header = fmt.Sprintf("otokuman%s（稼働中）", verSuffix)
		tooltip = fmt.Sprintf("otokuman%s - 稼働中 (%s)", verSuffix, st.WebURL)
	case StateDegraded:
		header = fmt.Sprintf("otokuman%s（一部機能低下）", verSuffix)
		tooltip = fmt.Sprintf("otokuman%s - 一部機能低下 (クリックしてメニュー)", verSuffix)
	case StateStopped:
		header = "otokuman（停止中）"
		tooltip = "otokuman - 停止中 (クリックしてメニュー)"
	default:
		header = "otokuman（確認中）"
		tooltip = "otokuman - 状態確認中"
	}
	return header, TruncateUTF16(tooltip, 127)
}

// TruncateUTF16 truncates s so its UTF-16 encoding uses at most maxUnits code units
// (required for Win32 NOTIFYICONDATAW.SzTip which holds 128 uint16 including NUL).
func TruncateUTF16(s string, maxUnits int) string {
	if maxUnits <= 0 {
		return ""
	}
	encoded := utf16.Encode([]rune(s))
	if len(encoded) <= maxUnits {
		return s
	}
	// Avoid splitting a UTF-16 surrogate pair
	cut := maxUnits
	if cut > 0 && encoded[cut-1] >= 0xD800 && encoded[cut-1] <= 0xDBFF {
		cut--
	}
	return string(utf16.Decode(encoded[:cut]))
}
