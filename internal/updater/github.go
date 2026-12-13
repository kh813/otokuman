package updater

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"otokuman/internal/version"
)

var allowedGitHubHosts = map[string]struct{}{
	"api.github.com":                        {},
	"github.com":                            {},
	"objects.githubusercontent.com":         {},
	"release-assets.githubusercontent.com":  {},
	"github-releases.githubusercontent.com": {},
}

type ReleaseAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

type GitHubRelease struct {
	TagName    string         `json:"tag_name"`
	Draft      bool           `json:"draft"`
	Prerelease bool           `json:"prerelease"`
	Assets     []ReleaseAsset `json:"assets"`
}

type ReleaseInfo struct {
	TagName      string
	Prerelease   bool
	ZipAsset     ReleaseAsset
	Checksums    ReleaseAsset
	ChecksumsSig ReleaseAsset
	NotModified  bool
}

// ReleaseClient fetches and validates releases from a build-time pinned GitHub repository.
type ReleaseClient struct {
	repo          string
	apiBaseURL    string
	token         string
	client        *http.Client
	allowTestHost string // strictly for local httptest.Server in tests

	mu        sync.Mutex
	etagCache map[string]string
	lastCache map[string]*ReleaseInfo
}

type ClientOption func(*ReleaseClient)

func WithAPIBaseURLForTest(baseURL string) ClientOption {
	return func(c *ReleaseClient) {
		c.apiBaseURL = strings.TrimRight(baseURL, "/")
		if u, err := url.Parse(baseURL); err == nil {
			c.allowTestHost = strings.ToLower(u.Hostname())
		}
	}
}

func WithRepoForTest(repo string) ClientOption {
	return func(c *ReleaseClient) { c.repo = repo }
}

func WithUpdateToken(tok string) ClientOption {
	return func(c *ReleaseClient) { c.token = strings.TrimSpace(tok) }
}

func WithDownloadTimeout(d time.Duration) ClientOption {
	return func(c *ReleaseClient) { c.client.Timeout = d }
}

func NewReleaseClient(opts ...ClientOption) *ReleaseClient {
	tok := strings.TrimSpace(os.Getenv("OTOKUMAN_UPDATE_TOKEN"))
	if tok == "" {
		// Fallback to spec 16.6 env var name
		tok = strings.TrimSpace(os.Getenv("VOUCHER_UPDATE_TOKEN"))
	}
	rc := &ReleaseClient{
		repo:       version.UpdateRepo,
		apiBaseURL: "https://api.github.com",
		token:      tok,
		etagCache:  make(map[string]string),
		lastCache:  make(map[string]*ReleaseInfo),
	}
	rc.client = &http.Client{
		Timeout: 60 * time.Second,
	}
	for _, o := range opts {
		o(rc)
	}
	// Validate EVERY redirect hop against the allowed domain allowlist (spec 16.6)
	rc.client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return fmt.Errorf("リダイレクト回数が上限を超えました")
		}
		if err := rc.validateURL(req.URL.String()); err != nil {
			return fmt.Errorf("許可されていないリダイレクト先を拒否しました: %w", err)
		}
		// Never leak Authorization header to redirected asset hosts
		if len(via) > 0 && !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
			req.Header.Del("Authorization")
		}
		return nil
	}
	return rc
}

func (c *ReleaseClient) validateURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("URL が不正です")
	}
	host := strings.ToLower(u.Hostname())
	if c.allowTestHost != "" && host == c.allowTestHost {
		if u.Scheme != "http" && u.Scheme != "https" {
			return fmt.Errorf("不正なスキームです")
		}
		return nil
	}
	if u.Scheme != "https" {
		return fmt.Errorf("HTTPS 以外の通信は禁止されています: %q", u.Scheme)
	}
	if u.User != nil {
		return fmt.Errorf("URL にユーザー情報を含めることはできません")
	}
	if _, ok := allowedGitHubHosts[host]; !ok {
		return fmt.Errorf("許可されていない更新元ホストです: %q", host)
	}
	return nil
}

// ExpectedAssetName returns the platform-specific release ZIP filename (spec 16.2).
func ExpectedAssetName(goos, goarch string) (string, error) {
	switch goos + "/" + goarch {
	case "windows/amd64":
		return "otokuman-win-x64.zip", nil
	case "darwin/arm64":
		return "otokuman-mac-arm64.zip", nil
	case "linux/amd64":
		return "otokuman-linux-x64.zip", nil
	default:
		return "", fmt.Errorf("未対応のプラットフォームです: %s/%s", goos, goarch)
	}
}

// CheckLatest fetches the latest release for the requested channel and validates assets & SemVer.
func (c *ReleaseClient) CheckLatest(ctx context.Context, channel, goos, goarch string) (*ReleaseInfo, error) {
	if channel != "stable" && channel != "prerelease" {
		return nil, fmt.Errorf("不正な更新チャンネルです: %q", channel)
	}
	assetName, err := ExpectedAssetName(goos, goarch)
	if err != nil {
		return nil, err
	}

	var endpoint string
	if channel == "stable" {
		endpoint = fmt.Sprintf("%s/repos/%s/releases/latest", c.apiBaseURL, c.repo)
	} else {
		endpoint = fmt.Sprintf("%s/repos/%s/releases?per_page=100", c.apiBaseURL, c.repo)
	}
	if err := c.validateURL(endpoint); err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "otokuman-updater")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	c.mu.Lock()
	if etag := c.etagCache[endpoint]; etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	c.mu.Unlock()

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("更新確認の通信に失敗しました: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		c.mu.Lock()
		cached := c.lastCache[endpoint]
		c.mu.Unlock()
		if cached != nil {
			cp := *cached
			cp.NotModified = true
			return &cp, nil
		}
		return &ReleaseInfo{NotModified: true}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub Releases API エラー (HTTP %d)", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}

	var chosen *GitHubRelease
	if channel == "stable" {
		var rel GitHubRelease
		if err := json.Unmarshal(body, &rel); err != nil {
			return nil, fmt.Errorf("リリース情報の解析に失敗しました: %w", err)
		}
		if rel.Draft || rel.Prerelease {
			return nil, fmt.Errorf("有効な Stable リリースが見つかりません")
		}
		sv, err := ParseSemVer(rel.TagName)
		if err != nil || sv.IsPrerelease() {
			return nil, fmt.Errorf("Stable リリースのタグが不正です: %q", rel.TagName)
		}
		chosen = &rel
	} else {
		var rels []GitHubRelease
		if err := json.Unmarshal(body, &rels); err != nil {
			return nil, fmt.Errorf("リリース一覧の解析に失敗しました: %w", err)
		}
		var bestSV SemVer
		for i := range rels {
			r := &rels[i]
			if r.Draft {
				continue
			}
			sv, err := ParseSemVer(r.TagName)
			if err != nil {
				continue
			}
			if chosen == nil || CompareSemVer(sv, bestSV) > 0 {
				chosen = r
				bestSV = sv
			}
		}
		if chosen == nil {
			return nil, fmt.Errorf("利用可能なリリースが見つかりません")
		}
	}

	info, err := c.extractReleaseInfo(chosen, assetName)
	if err != nil {
		return nil, err
	}

	c.mu.Lock()
	if et := resp.Header.Get("ETag"); et != "" {
		c.etagCache[endpoint] = et
	}
	c.lastCache[endpoint] = info
	c.mu.Unlock()
	return info, nil
}

func (c *ReleaseClient) extractReleaseInfo(rel *GitHubRelease, wantZip string) (*ReleaseInfo, error) {
	info := &ReleaseInfo{
		TagName:    rel.TagName,
		Prerelease: rel.Prerelease,
	}
	for _, a := range rel.Assets {
		switch a.Name {
		case wantZip:
			info.ZipAsset = a
		case "checksums.txt":
			info.Checksums = a
		case "checksums.txt.sig":
			info.ChecksumsSig = a
		}
	}
	if info.ZipAsset.BrowserDownloadURL == "" {
		return nil, fmt.Errorf("対象プラットフォームの配布 ZIP (%s) がリリースに含まれていません", wantZip)
	}
	if info.Checksums.BrowserDownloadURL == "" {
		return nil, fmt.Errorf("checksums.txt がリリースに含まれていません")
	}
	if info.ChecksumsSig.BrowserDownloadURL == "" {
		return nil, fmt.Errorf("署名ファイル (checksums.txt.sig) がリリースに含まれていません")
	}
	for _, u := range []string{
		info.ZipAsset.BrowserDownloadURL,
		info.Checksums.BrowserDownloadURL,
		info.ChecksumsSig.BrowserDownloadURL,
	} {
		if err := c.validateURL(u); err != nil {
			return nil, err
		}
	}
	return info, nil
}

// DownloadTo downloads rawURL to destPath after validating host & redirects, enforcing maxBytes.
func (c *ReleaseClient) DownloadTo(ctx context.Context, rawURL, destPath string, maxBytes int64) error {
	if err := c.validateURL(rawURL); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "otokuman-updater")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("ダウンロードに失敗しました: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ダウンロードエラー (HTTP %d)", resp.StatusCode)
	}

	if err := os.MkdirAll(filepath.Dir(destPath), 0o700); err != nil {
		return err
	}
	tmpPath := destPath + ".part"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}

	written, err := io.Copy(f, io.LimitReader(resp.Body, maxBytes+1))
	closeErr := f.Close()
	if err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("ダウンロードが中断されました: %w", err)
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return closeErr
	}
	if written > maxBytes {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("ダウンロードサイズが上限を超えています")
	}
	if resp.ContentLength > 0 && written != resp.ContentLength {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("ダウンロードが不完全です (%d / %d バイト)", written, resp.ContentLength)
	}
	return os.Rename(tmpPath, destPath)
}
