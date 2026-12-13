package ocr

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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

// RapidOCRProvider runs local Python RapidOCR (ONNX Runtime) as a subprocess with zero network calls.
type RapidOCRProvider struct {
	mu        sync.RWMutex
	pythonBin string
	timeout   time.Duration

	// Cache CheckReady briefly so /readyz polling stays fast.
	checkMu      sync.Mutex
	lastCheckAt  time.Time
	lastCheckOK  bool
	lastCheckMsg string
}

func NewRapidOCRProvider(cfg config.OCRConfig) *RapidOCRProvider {
	timeout := time.Duration(cfg.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	return &RapidOCRProvider{
		pythonBin: strings.TrimSpace(cfg.PythonBin),
		timeout:   timeout,
	}
}

func (p *RapidOCRProvider) resolvePythonBin() string {
	p.mu.RLock()
	configured := p.pythonBin
	p.mu.RUnlock()

	if configured != "" {
		if _, err := os.Stat(configured); err == nil {
			return configured
		}
		if lp, err := exec.LookPath(configured); err == nil {
			return lp
		}
		return configured
	}

	// Auto-detect dedicated ocr-venv inside DATA_DIR first
	if layout, err := paths.Resolve(); err == nil {
		candidates := []string{
			filepath.Join(layout.DataDir, "ocr-venv", "Scripts", "python.exe"),
			filepath.Join(layout.DataDir, "ocr-venv", "bin", "python3"),
			filepath.Join(layout.DataDir, "ocr-venv", "bin", "python"),
		}
		for _, c := range candidates {
			if st, err := os.Stat(c); err == nil && !st.IsDir() {
				return c
			}
		}
	}

	// Fallback to system Python on PATH
	names := []string{"python3", "python"}
	if runtime.GOOS == "windows" {
		names = []string{"python.exe", "python", "python3"}
	}
	for _, n := range names {
		if lp, err := exec.LookPath(n); err == nil {
			return lp
		}
	}
	return ""
}

func (p *RapidOCRProvider) GetModel() string {
	return "rapidocr-onnxruntime"
}

func (p *RapidOCRProvider) SetModel(_ string) {
	// RapidOCR uses bundled local ONNX models; model name is fixed.
}

func (p *RapidOCRProvider) ListModels(_ context.Context) ([]ModelInfo, error) {
	return []ModelInfo{
		{
			Name:          "rapidocr-onnxruntime",
			Family:        "rapidocr",
			ParameterSize: "PP-OCRv4 ONNX (~50MB)",
		},
	}, nil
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

func (p *RapidOCRProvider) runCheck(ctx context.Context) (bool, string) {
	pyBin := p.resolvePythonBin()
	if pyBin == "" {
		return false, "Python が見つかりません（setup.ps1 --setup-rapidocr を実行してください）"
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
		return true, fmt.Sprintf("利用可能 (%s)", resp.Engine)
	}
	if resp.Error != "" {
		return false, resp.Error + "（setup.ps1 --setup-rapidocr を実行してください）"
	}
	if err != nil {
		return false, fmt.Sprintf("RapidOCR 実行環境エラー (%s): setup.ps1 --setup-rapidocr を実行してください", filepath.Base(pyBin))
	}
	return false, "RapidOCR の応答を解析できませんでした"
}

func (p *RapidOCRProvider) Extract(ctx context.Context, jpegBytes []byte, categories []string) (*RawExtraction, string, error) {
	pyBin := p.resolvePythonBin()
	if pyBin == "" {
		return nil, "rapidocr-onnxruntime", fmt.Errorf("Python が見つかりません（setup.ps1 --setup-rapidocr を実行してください）")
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

	raw := ParseVoucherLines(resp.Lines, categories)
	engineName := resp.Engine
	if engineName == "" {
		engineName = "rapidocr-onnxruntime"
	}
	return raw, engineName, nil
}
