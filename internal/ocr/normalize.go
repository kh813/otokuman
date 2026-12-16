package ocr

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"otokuman/internal/clock"
	"otokuman/internal/domain"
)

// RawExtraction matches the VLM JSON output schema defined in spec section 7.4.
type RawExtraction struct {
	Issuer        *string `json:"issuer"`
	Title         *string `json:"title"`
	Kind          string  `json:"kind"`
	AmountText    *string `json:"amount_text"`
	ValidFromText *string `json:"valid_from_text"`
	ExpiresText   *string `json:"expires_text"`
	Code          *string `json:"code"`
	Conditions    *string `json:"conditions"`
	CategoryGuess *string `json:"category_guess"`
	RawText       string  `json:"raw_text,omitempty"`
}

// NormalizedResult is the verified candidate data returned to the confirmation form.
type NormalizedResult struct {
	Issuer         string             `json:"issuer"`
	Title          string             `json:"title"`
	Kind           domain.VoucherKind `json:"kind"`
	InitialAmount  *int64             `json:"initial_amount"`
	Unit           string             `json:"unit"`
	ValidFrom      string             `json:"valid_from"`
	ExpiresAt      string             `json:"expires_at"`
	Code           string             `json:"code"`
	CodeFormat     string             `json:"code_format"`
	CodeSource     string             `json:"code_source"` // "barcode" | "vlm" | ""
	Conditions     string             `json:"conditions"`
	CategoryGuess  string             `json:"category_guess"`
	NeedsReview    map[string]bool    `json:"needs_review"`
	Warnings       []string           `json:"warnings"`
	AmountText     string             `json:"amount_text,omitempty"`
	ValidFromText  string             `json:"valid_from_text,omitempty"`
	ExpiresText    string             `json:"expires_text,omitempty"`
	FallbackManual bool               `json:"fallback_manual,omitempty"`
}

var (
	reEraYMD     = regexp.MustCompile(`(令和|平成|昭和|R|H|S)\s*(元|\d{1,2})\s*[年/.\-]\s*(\d{1,2})\s*[月/.\-]\s*(\d{1,2})`)
	reEraYM      = regexp.MustCompile(`(令和|平成|昭和|R|H|S)\s*(元|\d{1,2})\s*[年/.\-]\s*(\d{1,2})\s*月?\s*(?:末|末日|まで)?`)
	reWesternYMD = regexp.MustCompile(`(\d{4})\s*[年/.\-]\s*(\d{1,2})\s*[月/.\-]\s*(\d{1,2})`)
	reWesternYM  = regexp.MustCompile(`(\d{4})\s*[年/.\-]\s*(\d{1,2})\s*月\s*(?:末|末日)`)
	reAmountNum  = regexp.MustCompile(`([0-9][0-9,]*)`)
)

func toHalfWidth(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= '０' && r <= '９':
			b.WriteRune(r - '０' + '0')
		case r >= 'Ａ' && r <= 'Ｚ':
			b.WriteRune(r - 'Ａ' + 'A')
		case r >= 'ａ' && r <= 'ｚ':
			b.WriteRune(r - 'ａ' + 'a')
		case r == '，':
			b.WriteRune(',')
		case r == '．':
			b.WriteRune('.')
		case r == '／':
			b.WriteRune('/')
		case r == '－' || r == 'ー' || r == '―':
			b.WriteRune('-')
		case r == '　':
			b.WriteRune(' ')
		case r == '￥':
			b.WriteRune('¥')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func eraOffset(era string) int {
	switch strings.ToUpper(era) {
	case "令和", "R":
		return 2018
	case "平成", "H":
		return 1988
	case "昭和", "S":
		return 1925
	default:
		return 0
	}
}

func parseEraYear(s string) (int, error) {
	if s == "元" {
		return 1, nil
	}
	return strconv.Atoi(s)
}

func lastDayOfMonth(year, month int) int {
	t := time.Date(year, time.Month(month)+1, 0, 0, 0, 0, 0, clock.JST())
	return t.Day()
}

// NormalizeDate parses Japanese date strings (including Japanese eras like 令和9年3月31日まで) into YYYY-MM-DD.
func NormalizeDate(raw string) (string, error) {
	s := strings.TrimSpace(toHalfWidth(raw))
	if s == "" {
		return "", nil
	}

	// 1. Japanese Era YMD
	if m := reEraYMD.FindStringSubmatch(s); m != nil {
		ey, err := parseEraYear(m[2])
		if err != nil || ey <= 0 {
			return "", fmt.Errorf("和暦の年が不正です: %q", raw)
		}
		year := eraOffset(m[1]) + ey
		month, _ := strconv.Atoi(m[3])
		day, _ := strconv.Atoi(m[4])
		return formatAndValidateDate(year, month, day, raw)
	}

	// 2. Western YMD
	if m := reWesternYMD.FindStringSubmatch(s); m != nil {
		year, _ := strconv.Atoi(m[1])
		month, _ := strconv.Atoi(m[2])
		day, _ := strconv.Atoi(m[3])
		return formatAndValidateDate(year, month, day, raw)
	}

	// 3. Western YM (月末)
	if m := reWesternYM.FindStringSubmatch(s); m != nil {
		year, _ := strconv.Atoi(m[1])
		month, _ := strconv.Atoi(m[2])
		if month < 1 || month > 12 {
			return "", fmt.Errorf("月が不正です: %q", raw)
		}
		return formatAndValidateDate(year, month, lastDayOfMonth(year, month), raw)
	}

	// 4. Era YM (令和9年3月末)
	if strings.Contains(s, "末") {
		if m := reEraYM.FindStringSubmatch(s); m != nil {
			ey, err := parseEraYear(m[2])
			if err != nil || ey <= 0 {
				return "", fmt.Errorf("和暦の年が不正です: %q", raw)
			}
			year := eraOffset(m[1]) + ey
			month, _ := strconv.Atoi(m[3])
			if month < 1 || month > 12 {
				return "", fmt.Errorf("月が不正です: %q", raw)
			}
			return formatAndValidateDate(year, month, lastDayOfMonth(year, month), raw)
		}
	}

	return "", fmt.Errorf("日付を解釈できませんでした: %q", raw)
}

func formatAndValidateDate(y, m, d int, raw string) (string, error) {
	if y < 1950 || y > 2100 || m < 1 || m > 12 || d < 1 || d > 31 {
		return "", fmt.Errorf("日付の範囲が不正です: %q", raw)
	}
	cand := fmt.Sprintf("%04d-%02d-%02d", y, m, d)
	if _, err := clock.ParseDate(cand); err != nil {
		return "", fmt.Errorf("存在しない日付です: %q", raw)
	}
	return cand, nil
}

// NormalizeAmount extracts integer amount, unit, and inferred kind from raw Japanese text.
func NormalizeAmount(raw string, hintKind string) (amount int64, unit string, kind domain.VoucherKind, err error) {
	s := strings.TrimSpace(toHalfWidth(raw))
	if s == "" {
		return 0, "", "", fmt.Errorf("金額・枚数が空です")
	}

	// Reject negative or decimal values (spec: integers only)
	if strings.Contains(s, "-") {
		return 0, "", "", fmt.Errorf("負の値は指定できません: %q", raw)
	}
	if strings.Contains(s, ".") {
		return 0, "", "", fmt.Errorf("小数は扱えません（整数のみ）: %q", raw)
	}

	m := reAmountNum.FindStringSubmatch(s)
	if m == nil {
		return 0, "", "", fmt.Errorf("数値を読み取れませんでした: %q", raw)
	}
	numStr := strings.ReplaceAll(m[1], ",", "")
	val, err := strconv.ParseInt(numStr, 10, 64)
	if err != nil || val <= 0 {
		return 0, "", "", fmt.Errorf("正の整数として解釈できませんでした: %q", raw)
	}

	lower := strings.ToLower(s)
	switch {
	case strings.Contains(lower, "pt") || strings.Contains(lower, "ポイント") || strings.Contains(lower, "point"):
		unit = "pt"
		kind = domain.KindPoints
	case strings.Contains(s, "枚"):
		unit = "枚"
		kind = domain.KindTicket
	case strings.Contains(s, "回"):
		unit = "回"
		kind = domain.KindTicket
	case strings.Contains(s, "円") || strings.Contains(s, "¥") || strings.Contains(lower, "yen"):
		unit = "円"
		kind = domain.KindAmount
	default:
		switch domain.VoucherKind(hintKind) {
		case domain.KindPoints:
			unit = "pt"
			kind = domain.KindPoints
		case domain.KindTicket:
			unit = "枚"
			kind = domain.KindTicket
		default:
			unit = "円"
			kind = domain.KindAmount
		}
	}
	return val, unit, kind, nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(*p)
}

// ValidateAndNormalize applies all Go-side normalization and review rules from spec section 7.4 & 7.5.
func ValidateAndNormalize(raw *RawExtraction, barcode BarcodeResult, validCategories []string, today string) NormalizedResult {
	res := NormalizedResult{
		Kind:        domain.KindAmount,
		Unit:        "円",
		NeedsReview: make(map[string]bool),
		Warnings:    []string{},
	}

	if raw != nil {
		res.Issuer = NormalizeJapaneseKanji(deref(raw.Issuer))
		res.Title = NormalizeJapaneseKanji(deref(raw.Title))
		res.Conditions = NormalizeJapaneseKanji(deref(raw.Conditions))
		res.AmountText = NormalizeJapaneseKanji(deref(raw.AmountText))
		res.ValidFromText = NormalizeJapaneseKanji(deref(raw.ValidFromText))
		res.ExpiresText = NormalizeJapaneseKanji(deref(raw.ExpiresText))

		if domain.VoucherKind(raw.Kind).Valid() {
			res.Kind = domain.VoucherKind(raw.Kind)
		}

		// Category guess must match an existing registered category (spec 7.5)
		catGuess := NormalizeJapaneseKanji(deref(raw.CategoryGuess))
		if catGuess != "" {
			for _, vc := range validCategories {
				if vc == catGuess {
					res.CategoryGuess = catGuess
					break
				}
			}
		}

		// Amount normalization
		if res.AmountText != "" {
			amt, unit, inferredKind, err := NormalizeAmount(res.AmountText, raw.Kind)
			if err != nil {
				res.NeedsReview["initial_amount"] = true
				res.Warnings = append(res.Warnings, "金額・枚数を正しく解釈できませんでした。確認してください。")
			} else {
				res.InitialAmount = &amt
				res.Unit = unit
				if !domain.VoucherKind(raw.Kind).Valid() {
					res.Kind = inferredKind
				}
			}
		} else {
			res.NeedsReview["initial_amount"] = true
		}

		// ValidFrom normalization
		if res.ValidFromText != "" {
			d, err := NormalizeDate(res.ValidFromText)
			if err != nil {
				res.NeedsReview["valid_from"] = true
				res.Warnings = append(res.Warnings, "利用開始日を解釈できませんでした。確認してください。")
			} else {
				res.ValidFrom = d
			}
		}

		// ExpiresAt normalization
		if res.ExpiresText != "" {
			d, err := NormalizeDate(res.ExpiresText)
			if err != nil {
				res.NeedsReview["expires_at"] = true
				res.Warnings = append(res.Warnings, "有効期限を解釈できませんでした。確認してください。")
			} else {
				res.ExpiresAt = d
				if today != "" && d < today {
					res.NeedsReview["expires_at"] = true
					res.Warnings = append(res.Warnings, fmt.Sprintf("有効期限 (%s) が過去の日付になっています。", d))
				}
			}
		}

		// VLM code is ALWAYS needs_review (spec 7.5)
		if vlmCode := deref(raw.Code); vlmCode != "" {
			res.Code = vlmCode
			res.CodeSource = "vlm"
			res.NeedsReview["code"] = true
		}
	}

	// Barcode detection ALWAYS takes priority over VLM reading (spec 7.2 & 7.5)
	if barcode.Found && barcode.Code != "" {
		res.Code = barcode.Code
		res.CodeFormat = barcode.Format
		res.CodeSource = "barcode"
		delete(res.NeedsReview, "code")
	}

	return res
}

// MarshalPersistedJSON serializes structured OCR output for DB storage, omitting raw_text by default (spec 7.6).
func MarshalPersistedJSON(raw *RawExtraction, saveRawText bool) string {
	if raw == nil {
		return ""
	}
	clone := *raw
	if !saveRawText {
		clone.RawText = ""
	}
	b, err := json.Marshal(clone)
	if err != nil {
		return ""
	}
	return string(b)
}
