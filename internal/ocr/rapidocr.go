package ocr

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"otokuman/internal/config"
	"otokuman/internal/paths"
)

//go:embed rapidocr_extract.py
var rapidOCRScript string

// OCRLine is a single recognized text line with bounding box coordinates from RapidOCR.
type OCRLine struct {
	Text   string  `json:"text"`
	Score  float64 `json:"score"`
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Height float64 `json:"height"`
}

type rapidOCRResponse struct {
	OK     bool      `json:"ok"`
	Engine string    `json:"engine"`
	Error  string    `json:"error"`
	Lines  []OCRLine `json:"lines"`
}

// RapidOCRProvider runs local Python RapidOCR (ONNX Runtime) for fast text transcription (1-2s),
// and optionally passes the transcribed text (no image!) to local Ollama LLM for accurate
// structured field classification (issuer / title / amount / points / dates / conditions).
// If Ollama is not configured or unavailable, it automatically falls back to Go rule parsing.
type RapidOCRProvider struct {
	mu        sync.RWMutex
	pythonBin string
	timeout   time.Duration

	// Optional local Ollama text LLM for structured field analysis (loopback-only)
	ollamaBaseURL string
	ollamaModel   string
	keepAlive     string
	httpClient    *http.Client

	// Cache CheckReady briefly so /readyz polling stays fast.
	checkMu      sync.Mutex
	lastCheckAt  time.Time
	lastCheckOK  bool
	lastCheckMsg string
}

func NewRapidOCRProvider(cfg config.OCRConfig, httpClient *http.Client) *RapidOCRProvider {
	timeout := time.Duration(cfg.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = "http://127.0.0.1:11434"
	}
	// Enforce loopback-only even for optional text LLM structuring
	if err := config.ValidateLoopbackURL(baseURL); err != nil {
		baseURL = ""
	}
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout: timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	keepAlive := strings.TrimSpace(cfg.KeepAlive)
	if keepAlive == "" {
		keepAlive = "5m"
	}
	return &RapidOCRProvider{
		pythonBin:     strings.TrimSpace(cfg.PythonBin),
		timeout:       timeout,
		ollamaBaseURL: baseURL,
		ollamaModel:   strings.TrimSpace(cfg.Model),
		keepAlive:     keepAlive,
		httpClient:    httpClient,
	}
}

func (p *RapidOCRProvider) candidatePaths() []string {
	var baseDirs []string
	seen := make(map[string]bool)
	addDir := func(d string) {
		d = strings.TrimSpace(d)
		if d == "" || seen[d] {
			return
		}
		seen[d] = true
		baseDirs = append(baseDirs, d)
	}

	if exePath, err := os.Executable(); err == nil && exePath != "" {
		addDir(filepath.Dir(exePath))
	}
	if layout, err := paths.Resolve(); err == nil {
		addDir(layout.InstallDir)
		addDir(layout.DataDir)
	}

	var out []string
	for _, dir := range baseDirs {
		if runtime.GOOS == "windows" {
			out = append(out,
				filepath.Join(dir, "venv", "Scripts", "python.exe"),
				filepath.Join(dir, "venv", "bin", "python.exe"),
				filepath.Join(dir, "ocr-venv", "Scripts", "python.exe"),
				filepath.Join(dir, "python", "python.exe"),
			)
		} else {
			out = append(out,
				filepath.Join(dir, "venv", "bin", "python3"),
				filepath.Join(dir, "venv", "bin", "python"),
				filepath.Join(dir, "ocr-venv", "bin", "python3"),
				filepath.Join(dir, "ocr-venv", "bin", "python"),
				filepath.Join(dir, "python", "bin", "python3"),
			)
		}
	}
	return out
}

func (p *RapidOCRProvider) resolvePythonBin() string {
	p.mu.RLock()
	configured := p.pythonBin
	p.mu.RUnlock()

	// 1. Use explicitly configured python_bin ONLY if it actually exists on disk or PATH.
	//    If it points to a stale/removed path, fall through to auto-detection in INSTALL_DIR/venv.
	if configured != "" {
		if st, err := os.Stat(configured); err == nil && !st.IsDir() {
			return configured
		}
		if lp, err := exec.LookPath(configured); err == nil {
			if runtime.GOOS != "windows" || !strings.Contains(strings.ToLower(lp), "windowsapps") {
				return lp
			}
		}
	}

	// 2. Prefer venv / ocr-venv / portable python adjacent to the running Go binary (INSTALL_DIR/venv)
	for _, c := range p.candidatePaths() {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}

	// 3. Fallback to system Python on PATH (ignore Windows Microsoft Store dummy stub)
	names := []string{"python3", "python"}
	if runtime.GOOS == "windows" {
		names = []string{"python.exe", "python", "python3"}
	}
	for _, n := range names {
		if lp, err := exec.LookPath(n); err == nil {
			if runtime.GOOS == "windows" && strings.Contains(strings.ToLower(lp), "windowsapps") {
				continue
			}
			return lp
		}
	}
	return ""
}

func (p *RapidOCRProvider) GetModel() string {
	p.mu.RLock()
	m := p.ollamaModel
	p.mu.RUnlock()
	if m != "" {
		return m
	}
	return "rapidocr-onnxruntime"
}

func (p *RapidOCRProvider) GetAnalysisModel() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.ollamaModel
}

func (p *RapidOCRProvider) SetModel(model string) {
	m := strings.TrimSpace(model)
	if m == "rapidocr-onnxruntime" {
		m = ""
	}
	p.mu.Lock()
	p.ollamaModel = m
	p.mu.Unlock()

	// Invalidate CheckReady cache so status message reflects the new model immediately
	p.checkMu.Lock()
	p.lastCheckAt = time.Time{}
	p.checkMu.Unlock()
}

func (p *RapidOCRProvider) ListModels(ctx context.Context) ([]ModelInfo, error) {
	p.mu.RLock()
	baseURL := p.ollamaBaseURL
	client := p.httpClient
	p.mu.RUnlock()

	if baseURL != "" {
		ol := &OllamaProvider{baseURL: baseURL, client: client}
		if list, err := ol.ListModels(ctx); err == nil {
			return list, nil
		}
	}
	return []ModelInfo{}, nil
}

func (p *RapidOCRProvider) CheckReady(ctx context.Context) (bool, string) {
	p.checkMu.Lock()
	if time.Since(p.lastCheckAt) < 15*time.Second && !p.lastCheckAt.IsZero() {
		ok, msg := p.lastCheckOK, p.lastCheckMsg
		p.checkMu.Unlock()
		return ok, msg
	}
	p.checkMu.Unlock()

	ok, msg := p.runCheck(ctx)

	p.checkMu.Lock()
	p.lastCheckAt = time.Now()
	p.lastCheckOK = ok
	p.lastCheckMsg = msg
	p.checkMu.Unlock()
	return ok, msg
}

func ctlRapidOCRHint() string {
	return `otokuman-ctl --setup-rapidocr`
}

func (p *RapidOCRProvider) runCheck(ctx context.Context) (bool, string) {
	pyBin := p.resolvePythonBin()
	if pyBin == "" {
		hint := ""
		if cands := p.candidatePaths(); len(cands) > 0 {
			hint = fmt.Sprintf(" (期待パス例: %s)", cands[0])
		}
		return false, "Python が見つかりません" + hint + " — " + ctlRapidOCRHint() + " を実行してください"
	}

	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	cmd := exec.CommandContext(tctx, pyBin, "-X", "utf8", "-c", rapidOCRScript, "--check")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()

	var resp rapidOCRResponse
	if jerr := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &resp); jerr == nil && resp.OK {
		engine := resp.Engine
		if engine == "" {
			engine = "rapidocr_onnxruntime"
		}
		p.mu.RLock()
		model := p.ollamaModel
		baseURL := p.ollamaBaseURL
		client := p.httpClient
		p.mu.RUnlock()

		if model != "" && baseURL != "" {
			ol := &OllamaProvider{baseURL: baseURL, model: model, client: client}
			if olOK, _ := ol.CheckReady(tctx); olOK {
				return true, fmt.Sprintf("利用可能 (%s + Ollama分析: %s)", engine, model)
			}
			return true, fmt.Sprintf("利用可能 (%s / Ollama未接続のためルール解析で動作)", engine)
		}
		return true, fmt.Sprintf("利用可能 (%s / ルール解析)", engine)
	}
	if resp.Error != "" {
		return false, resp.Error + "（" + ctlRapidOCRHint() + " を実行してください）"
	}
	if err != nil {
		errSnippet := strings.TrimSpace(stderr.String())
		if len(errSnippet) > 160 {
			errSnippet = errSnippet[:160]
		}
		if errSnippet != "" {
			return false, fmt.Sprintf("RapidOCR 実行エラー (%s): %s", pyBin, errSnippet)
		}
		return false, fmt.Sprintf("RapidOCR 実行エラー (%s): %v", pyBin, err)
	}
	return false, "RapidOCR の応答を解析できませんでした"
}

func buildTextStructuringPrompt(ocrText string, categories []string) string {
	catList := strings.Join(categories, " / ")
	if catList == "" {
		catList = "飲食 / 買い物 / 交通 / レジャー / その他"
	}
	return fmt.Sprintf(`以下は日本の株主優待券・優待乗車券・商品券・クーポン・ポイント券の画像を OCR で文字起こししたテキストです。
このテキストから券面の情報を分析し、指定された JSON スキーマのみを返してください。
【言語・文字ルール（厳守）】
- すべての出力は必ず日本語（日本の常用漢字・新字体、ひらがな、カタカナ、英数字）のみで記述してください。
- 中国語の簡体字・繁体字（例: 车・铁・发・优・东・电・运・买・卖・张・团・联・关・广・馆・饭・饮 等）は絶対に使用しないでください。
- OCR テキストに簡体字や誤字が混入している場合（例: 「乘车券」→「乗車券」、「铁道」→「鉄道」、「股东优待」→「株主優待」）は、正しい日本の漢字（新字体）に直して出力してください。
【抽出項目】
- issuer: 発行元（鉄道会社名・企業名・店舗グループ名・ブランド名など）
- title: 券種名・内容（株主優待乗車券、株主優待お食事券、割引券、ポイント券など）
- kind: 金額なら "amount"、ポイントなら "points"、枚数/回数券/乗車券なら "ticket"
- amount_text: 優待の価値を表す金額・ポイント・枚数の表記（例: "1,000円", "500pt", "1枚"）。「3,000円以上お買い上げで500円割引」のような条件文の金額ではなく、実際に使える割引額・額面・枚数を選んでください
- valid_from_text: 利用開始日の表記（記載があれば）
- expires_text: 有効期限の表記（和暦・西暦そのまま）
- code: 券番号・PIN・クーポンコード（記載があれば）
- conditions: 利用条件・対象区間・対象店舗・お釣り不可などの注意事項
- category_guess: 次のカテゴリ候補から最も近いもの1つ（該当なければ null）: %s
- テキストに書かれていない情報は推測で捏造せず null を入れてください。

--- OCR 文字起こし結果 ---
%s`, catList, ocrText)
}

func formatOrderedOCRText(inLines []OCRLine) string {
	lines := make([]OCRLine, 0, len(inLines))
	for _, l := range inLines {
		t := strings.TrimSpace(l.Text)
		if t == "" {
			continue
		}
		l.Text = t
		lines = append(lines, l)
	}
	sort.SliceStable(lines, func(i, j int) bool {
		dy := lines[i].Y - lines[j].Y
		if dy < -14 || dy > 14 {
			return lines[i].Y < lines[j].Y
		}
		return lines[i].X < lines[j].X
	})
	parts := make([]string, 0, len(lines))
	for _, l := range lines {
		parts = append(parts, l.Text)
	}
	return strings.Join(parts, "\n")
}

func (p *RapidOCRProvider) analyzeTextWithOllama(ctx context.Context, ocrText string, categories []string) (*RawExtraction, string, error) {
	p.mu.RLock()
	baseURL := p.ollamaBaseURL
	model := p.ollamaModel
	keepAlive := p.keepAlive
	client := p.httpClient
	p.mu.RUnlock()

	if baseURL == "" || model == "" {
		return nil, "", fmt.Errorf("ollama text model not configured")
	}
	if err := config.ValidateLoopbackURL(baseURL); err != nil {
		return nil, "", err
	}

	// Text-only chat payload (NO images -> 5x-15x faster than VLM!)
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
				"content": buildTextStructuringPrompt(ocrText, categories),
			},
		},
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/chat", bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("Ollama エラー応答 (HTTP %d)", resp.StatusCode)
	}

	var chatResp struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(respBytes, &chatResp); err != nil {
		return nil, "", err
	}
	content := extractJSONObject(chatResp.Message.Content)
	var out RawExtraction
	if err := json.Unmarshal([]byte(content), &out); err != nil {
		return nil, "", err
	}
	out.RawText = ocrText
	return &out, model, nil
}

func (p *RapidOCRProvider) Extract(ctx context.Context, jpegBytes []byte, categories []string) (*RawExtraction, string, error) {
	pyBin := p.resolvePythonBin()
	if pyBin == "" {
		return nil, "rapidocr-onnxruntime", fmt.Errorf("Python が見つかりません（%s を実行してください）", ctlRapidOCRHint())
	}

	tmpFile, err := os.CreateTemp("", "otokuman-ocr-*.jpg")
	if err != nil {
		return nil, "rapidocr-onnxruntime", fmt.Errorf("一時画像ファイルの作成に失敗しました: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)

	if _, err := tmpFile.Write(jpegBytes); err != nil {
		tmpFile.Close()
		return nil, "rapidocr-onnxruntime", fmt.Errorf("一時画像ファイルの書き込みに失敗しました: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return nil, "rapidocr-onnxruntime", err
	}

	tctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()

	// Step 1: Fast local Python RapidOCR transcription (image -> text lines)
	cmd := exec.CommandContext(tctx, pyBin, "-X", "utf8", "-c", rapidOCRScript, tmpPath)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	outBytes := bytes.TrimSpace(stdout.Bytes())
	var resp rapidOCRResponse
	if err := json.Unmarshal(outBytes, &resp); err != nil {
		if runErr != nil {
			return nil, "rapidocr-onnxruntime", fmt.Errorf("RapidOCR の実行に失敗しました: %w (%s)", runErr, strings.TrimSpace(stderr.String()))
		}
		return nil, "rapidocr-onnxruntime", fmt.Errorf("RapidOCR 出力の解析に失敗しました: %w", err)
	}
	if !resp.OK {
		if resp.Error != "" {
			return nil, "rapidocr-onnxruntime", fmt.Errorf("RapidOCR エラー: %s", resp.Error)
		}
		return nil, "rapidocr-onnxruntime", fmt.Errorf("RapidOCR の処理に失敗しました")
	}

	engineName := resp.Engine
	if engineName == "" {
		engineName = "rapidocr-onnxruntime"
	}

	// Normalize any residual Simplified Chinese / non-Shinjitai glyphs into Japanese kanji
	for i := range resp.Lines {
		resp.Lines[i].Text = NormalizeJapaneseKanji(resp.Lines[i].Text)
	}

	orderedText := formatOrderedOCRText(resp.Lines)

	// Step 2: If an Ollama text model is configured, classify the transcribed text via Ollama LLM (fast, text-only!).
	// Automatically falls back to deterministic Go rule parser if Ollama is stopped or returns an error.
	if orderedText != "" && p.GetAnalysisModel() != "" {
		if llmRaw, llmModel, llmErr := p.analyzeTextWithOllama(tctx, orderedText, categories); llmErr == nil && llmRaw != nil {
			return llmRaw, engineName + "+" + llmModel, nil
		}
	}

	raw := ParseVoucherLines(resp.Lines, categories)
	return raw, engineName, nil
}
