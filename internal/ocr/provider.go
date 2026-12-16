package ocr

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"otokuman/internal/config"
)

// ModelInfo describes a model installed in the local Ollama / OpenAI-compatible runtime.
type ModelInfo struct {
	Name          string `json:"name"`
	SizeBytes     int64  `json:"size_bytes,omitempty"`
	ParameterSize string `json:"parameter_size,omitempty"`
	Family        string `json:"family,omitempty"`
	ModifiedAt    string `json:"modified_at,omitempty"`
}

// Provider abstracts local VLM OCR engines (Ollama / OpenAI-compatible local server).
type Provider interface {
	Extract(ctx context.Context, jpegBytes []byte, categories []string) (*RawExtraction, string, error)
	CheckReady(ctx context.Context) (bool, string)
}

// ModelManager is optionally implemented by providers that support listing installed models and hot-switching the active model.
type ModelManager interface {
	ListModels(ctx context.Context) ([]ModelInfo, error)
	GetModel() string
	SetModel(model string)
}

// NewProvider constructs the configured local OCRProvider, rejecting any non-loopback base_url.
func NewProvider(cfg config.OCRConfig, httpClient *http.Client) (Provider, error) {
	if cfg.Provider == "rapidocr" {
		return NewRapidOCRProvider(cfg, httpClient), nil
	}
	if err := config.ValidateLoopbackURL(cfg.BaseURL); err != nil {
		return nil, fmt.Errorf("OCR プロバイダの初期化を拒否しました: %w", err)
	}
	if httpClient == nil {
		timeout := time.Duration(cfg.TimeoutSec) * time.Second
		if timeout <= 0 {
			timeout = 120 * time.Second
		}
		httpClient = &http.Client{
			Timeout: timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	switch cfg.Provider {
	case "ollama":
		return &OllamaProvider{
			baseURL:   base,
			model:     strings.TrimSpace(cfg.Model),
			keepAlive: cfg.KeepAlive,
			client:    httpClient,
		}, nil
	case "openai_compat":
		return &OpenAICompatProvider{
			baseURL: base,
			model:   strings.TrimSpace(cfg.Model),
			client:  httpClient,
		}, nil
	default:
		return nil, fmt.Errorf("未対応の OCR プロバイダです: %q", cfg.Provider)
	}
}

func buildPrompt(categories []string) string {
	catList := strings.Join(categories, " / ")
	return fmt.Sprintf(`あなたは日本の株主優待券・優待乗車券・クーポン・ポイント券の読み取り専用アシスタントです。
画像に書かれている内容だけを抽出してください。
すべての出力テキストは必ず日本語（日本の常用漢字・新字体、ひらがな、カタカナ、英数字）のみで記述し、中国語の簡体字・繁体字（例: 车・铁・发・优・东・电・运 等）は絶対に使用しないでください。
書かれていない項目は必ず null にしてください。推測や補完はしないでください。
日付や金額は画像の表記どおりの文字列で返してください（和暦や「まで」もそのまま）。
category_guess は次の登録済みカテゴリ名から最も近いものを1つ選ぶか、該当なければ null にしてください: [%s]
出力は指定された JSON スキーマのみ返してください。`, catList)
}

func outputJSONSchema() map[string]any {
	strOrNull := map[string]any{"type": []string{"string", "null"}}
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"issuer":          strOrNull,
			"title":           strOrNull,
			"kind":            map[string]any{"type": "string", "enum": []string{"ticket", "points", "amount", "unknown"}},
			"amount_text":     strOrNull,
			"valid_from_text": strOrNull,
			"expires_text":    strOrNull,
			"code":            strOrNull,
			"conditions":      strOrNull,
			"category_guess":  strOrNull,
			"raw_text":        map[string]any{"type": "string"},
		},
		"required": []string{"issuer", "title", "kind", "amount_text", "valid_from_text", "expires_text", "code", "conditions", "category_guess", "raw_text"},
	}
}

// --- Ollama Provider ---

type OllamaProvider struct {
	mu        sync.RWMutex
	baseURL   string
	model     string
	keepAlive string
	client    *http.Client
}

func (p *OllamaProvider) GetModel() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.model
}

func (p *OllamaProvider) SetModel(model string) {
	p.mu.Lock()
	p.model = strings.TrimSpace(model)
	p.mu.Unlock()
}

func (p *OllamaProvider) ListModels(ctx context.Context) ([]ModelInfo, error) {
	if err := config.ValidateLoopbackURL(p.baseURL); err != nil {
		return nil, err
	}
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(checkCtx, http.MethodGet, p.baseURL+"/api/tags", nil)
	if err != nil {
		return nil, fmt.Errorf("Ollama リクエストの作成に失敗しました")
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Ollama に接続できません")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Ollama が異常応答を返しました (HTTP %d)", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("Ollama 応答の読み込みに失敗しました")
	}
	var tags struct {
		Models []struct {
			Name       string `json:"name"`
			Size       int64  `json:"size"`
			ModifiedAt string `json:"modified_at"`
			Details    struct {
				Family        string `json:"family"`
				ParameterSize string `json:"parameter_size"`
			} `json:"details"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &tags); err != nil {
		return nil, fmt.Errorf("Ollama モデル一覧の解析に失敗しました")
	}
	out := make([]ModelInfo, 0, len(tags.Models))
	for _, m := range tags.Models {
		out = append(out, ModelInfo{
			Name:          m.Name,
			SizeBytes:     m.Size,
			ParameterSize: m.Details.ParameterSize,
			Family:        m.Details.Family,
			ModifiedAt:    m.ModifiedAt,
		})
	}
	return out, nil
}

func (p *OllamaProvider) CheckReady(ctx context.Context) (bool, string) {
	model := p.GetModel()
	if model == "" {
		return false, "ocr.model が設定されていません"
	}
	models, err := p.ListModels(ctx)
	if err != nil {
		return false, err.Error()
	}
	for _, m := range models {
		if m.Name == model || strings.TrimSuffix(m.Name, ":latest") == model {
			return true, "利用可能 (" + model + ")"
		}
	}
	return false, fmt.Sprintf("モデル %q が Ollama に導入されていません", model)
}

func (p *OllamaProvider) Extract(ctx context.Context, jpegBytes []byte, categories []string) (*RawExtraction, string, error) {
	if err := config.ValidateLoopbackURL(p.baseURL); err != nil {
		return nil, "", err
	}
	model := p.GetModel()
	if model == "" {
		return nil, "", fmt.Errorf("OCR モデルが未設定です")
	}

	b64 := base64.StdEncoding.EncodeToString(jpegBytes)
	keepAlive := p.keepAlive
	if keepAlive == "" {
		keepAlive = "5m"
	}

	payload := map[string]any{
		"model":      model,
		"stream":     false,
		"think":      false,
		"keep_alive": keepAlive,
		"options": map[string]any{
			"temperature": 0,
			"num_predict": 512,
		},
		"format": outputJSONSchema(),
		"messages": []map[string]any{
			{
				"role":    "user",
				"content": buildPrompt(categories),
				"images":  []string{b64},
			},
		},
	}

	// Spec section 7.5: retry once if returned JSON is malformed.
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		raw, err := p.callOnce(ctx, payload)
		if err == nil {
			return raw, model, nil
		}
		lastErr = err
		if !isMalformedJSONErr(err) {
			break
		}
	}
	return nil, model, lastErr
}

type malformedJSONError struct {
	err error
}

func (e malformedJSONError) Error() string {
	return "OCR 結果 JSON の解析に失敗しました: " + e.err.Error()
}
func (e malformedJSONError) Unwrap() error { return e.err }

func isMalformedJSONErr(err error) bool {
	_, ok := err.(malformedJSONError)
	return ok
}

func (p *OllamaProvider) callOnce(ctx context.Context, payload map[string]any) (*RawExtraction, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/api/chat", bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Ollama 呼び出しに失敗しました: %w", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("Ollama 応答の読み込みに失敗しました: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Ollama エラー応答 (HTTP %d)", resp.StatusCode)
	}

	var chatResp struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(respBytes, &chatResp); err != nil {
		return nil, malformedJSONError{err: err}
	}
	content := extractJSONObject(chatResp.Message.Content)
	var out RawExtraction
	if err := json.Unmarshal([]byte(content), &out); err != nil {
		return nil, malformedJSONError{err: err}
	}
	return &out, nil
}

// --- OpenAI-compatible local provider (e.g. OpenVINO Model Server on 127.0.0.1) ---

type OpenAICompatProvider struct {
	mu      sync.RWMutex
	baseURL string
	model   string
	client  *http.Client
}

func (p *OpenAICompatProvider) GetModel() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.model
}

func (p *OpenAICompatProvider) SetModel(model string) {
	p.mu.Lock()
	p.model = strings.TrimSpace(model)
	p.mu.Unlock()
}

func (p *OpenAICompatProvider) ListModels(ctx context.Context) ([]ModelInfo, error) {
	if err := config.ValidateLoopbackURL(p.baseURL); err != nil {
		return nil, err
	}
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(checkCtx, http.MethodGet, p.baseURL+"/v1/models", nil)
	if err != nil {
		return nil, fmt.Errorf("OCR サーバ確認リクエストの作成に失敗しました")
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ローカル OCR サーバに接続できません")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ローカル OCR サーバが異常応答を返しました (HTTP %d)", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	var res struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, err
	}
	out := make([]ModelInfo, 0, len(res.Data))
	for _, m := range res.Data {
		if m.ID != "" {
			out = append(out, ModelInfo{Name: m.ID})
		}
	}
	return out, nil
}

func (p *OpenAICompatProvider) CheckReady(ctx context.Context) (bool, string) {
	model := p.GetModel()
	if model == "" {
		return false, "ocr.model が設定されていません"
	}
	if _, err := p.ListModels(ctx); err != nil {
		return false, err.Error()
	}
	return true, "利用可能 (" + model + ")"
}

func (p *OpenAICompatProvider) Extract(ctx context.Context, jpegBytes []byte, categories []string) (*RawExtraction, string, error) {
	if err := config.ValidateLoopbackURL(p.baseURL); err != nil {
		return nil, "", err
	}
	model := p.GetModel()
	if model == "" {
		return nil, "", fmt.Errorf("OCR モデルが未設定です")
	}

	dataURL := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jpegBytes)
	payload := map[string]any{
		"model":           model,
		"temperature":     0,
		"response_format": map[string]any{"type": "json_object"},
		"messages": []map[string]any{
			{
				"role": "user",
				"content": []map[string]any{
					{"type": "text", "text": buildPrompt(categories)},
					{"type": "image_url", "image_url": map[string]any{"url": dataURL}},
				},
			},
		},
	}

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		raw, err := p.callOnce(ctx, payload)
		if err == nil {
			return raw, model, nil
		}
		lastErr = err
		if !isMalformedJSONErr(err) {
			break
		}
	}
	return nil, model, lastErr
}

func (p *OpenAICompatProvider) callOnce(ctx context.Context, payload map[string]any) (*RawExtraction, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/v1/chat/completions", bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ローカル OCR サーバ呼び出しに失敗しました: %w", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ローカル OCR サーバエラー (HTTP %d)", resp.StatusCode)
	}

	var oaResp struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBytes, &oaResp); err != nil || len(oaResp.Choices) == 0 {
		return nil, malformedJSONError{err: fmt.Errorf("choices が空または不正です")}
	}
	content := extractJSONObject(oaResp.Choices[0].Message.Content)
	var out RawExtraction
	if err := json.Unmarshal([]byte(content), &out); err != nil {
		return nil, malformedJSONError{err: err}
	}
	return &out, nil
}

func extractJSONObject(s string) string {
	s = strings.TrimSpace(s)
	// Strip markdown code fences if present
	if strings.HasPrefix(s, "```") {
		if idx := strings.Index(s, "\n"); idx >= 0 {
			s = s[idx+1:]
		}
		s = strings.TrimSuffix(strings.TrimSpace(s), "```")
		s = strings.TrimSpace(s)
	}
	start := strings.IndexByte(s, '{')
	end := strings.LastIndexByte(s, '}')
	if start >= 0 && end > start {
		return s[start : end+1]
	}
	return s
}
