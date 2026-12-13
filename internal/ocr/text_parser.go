package ocr

import (
	"regexp"
	"sort"
	"strings"
)

var (
	reYenPrefix   = regexp.MustCompile(`[¥￥]\s*([0-9][0-9,]*)`)
	reYenSuffix   = regexp.MustCompile(`([0-9][0-9,]*)\s*円`)
	rePointsToken = regexp.MustCompile(`(?i)([0-9][0-9,]*)\s*(?:pt|ポイント|P\b)`)
	reTicketToken = regexp.MustCompile(`([0-9][0-9,]*)\s*(?:枚|回分|回)`)
	reCodeLabeled = regexp.MustCompile(`(?i)(?:No\.?|券番号|番号|コード|クーポンコード|PIN|ID)\s*[:：#]?\s*([A-Za-z0-9][A-Za-z0-9\-]{3,31})`)
	reDateAny     = regexp.MustCompile(`(?:(?:令和|平成|昭和|R|H|S)\s*(?:元|\d{1,2})\s*[年/.\-]\s*\d{1,2}\s*[月/.\-]\s*\d{1,2}日?|(?:令和|平成|昭和|R|H|S)\s*(?:元|\d{1,2})\s*[年/.\-]\s*\d{1,2}\s*月\s*(?:末|末日|まで)?|\d{4}\s*[年/.\-]\s*\d{1,2}\s*[月/.\-]\s*\d{1,2}日?|\d{4}\s*[年/.\-]\s*\d{1,2}\s*月\s*(?:末|末日))`)
)

// ParseVoucherLines converts RapidOCR recognized lines (with bounding box geometry)
// into structured voucher candidate fields for the confirmation form.
func ParseVoucherLines(inLines []OCRLine, categories []string) *RawExtraction {
	lines := make([]OCRLine, 0, len(inLines))
	for _, l := range inLines {
		txt := strings.TrimSpace(l.Text)
		if txt == "" {
			continue
		}
		l.Text = txt
		lines = append(lines, l)
	}

	// Sort top-to-bottom, grouping lines on roughly the same horizontal band left-to-right
	sort.SliceStable(lines, func(i, j int) bool {
		dy := lines[i].Y - lines[j].Y
		if dy < -14 || dy > 14 {
			return lines[i].Y < lines[j].Y
		}
		return lines[i].X < lines[j].X
	})

	rawTexts := make([]string, 0, len(lines))
	for _, l := range lines {
		rawTexts = append(rawTexts, l.Text)
	}
	fullText := strings.Join(rawTexts, "\n")

	out := &RawExtraction{
		Kind:    "amount",
		RawText: fullText,
	}
	if len(lines) == 0 {
		return out
	}

	// 1. Extract issuer & title
	issuer, title := extractIssuerAndTitle(lines)
	if issuer != "" {
		out.Issuer = &issuer
	}
	if title != "" {
		out.Title = &title
	}

	// 2. Extract amount / kind
	kind, amtText := extractAmountAndKind(lines)
	if kind != "" {
		out.Kind = kind
	}
	if amtText != "" {
		out.AmountText = &amtText
	}

	// 3. Extract valid_from / expires_at
	validFrom, expires := extractDateRange(lines)
	if validFrom != "" {
		out.ValidFromText = &validFrom
	}
	if expires != "" {
		out.ExpiresText = &expires
	}

	// 4. Extract voucher code / PIN
	if code := extractCodeFromLines(lines); code != "" {
		out.Code = &code
	}

	// 5. Extract usage conditions
	if cond := extractConditions(lines); cond != "" {
		out.Conditions = &cond
	}

	// 6. Guess category from full text against user's configured categories
	if cat := guessCategory(fullText, categories); cat != "" {
		out.CategoryGuess = &cat
	}

	return out
}

func extractIssuerAndTitle(lines []OCRLine) (issuer string, title string) {
	issuerKeywords := []string{"株式会社", "(株)", "（株）", "ホールディングス", "グループ", "コーポレーション", "フーズ", "ダイニング", "ジャパン", "ストア", "鉄道", "航空", "ホテル", "ドラッグ"}
	titleKeywords := []string{"株主優待", "お食事券", "食事券", "優待券", "ご優待", "割引券", "商品券", "ギフト券", "ご利用券", "利用券", "クーポン", "回数券", "引換券", "ポイント券", "無料券"}

	for _, l := range lines {
		t := l.Text
		if issuer == "" {
			for _, kw := range issuerKeywords {
				if strings.Contains(t, kw) {
					issuer = t
					break
				}
			}
		}
		if title == "" {
			for _, kw := range titleKeywords {
				if strings.Contains(t, kw) {
					title = t
					break
				}
			}
		}
	}

	// Fallback: pick top/prominent non-date/non-condition lines
	for _, l := range lines {
		t := l.Text
		hw := toHalfWidth(t)
		if strings.HasPrefix(t, "※") || reDateAny.MatchString(hw) || isMostlyNumeric(hw) {
			continue
		}
		if len([]rune(t)) < 2 || len([]rune(t)) > 40 {
			continue
		}
		if issuer == "" && t != title {
			issuer = t
		} else if title == "" && t != issuer {
			title = t
		}
		if issuer != "" && title != "" {
			break
		}
	}
	return issuer, title
}

func isMostlyNumeric(hw string) bool {
	digits := 0
	letters := 0
	for _, r := range hw {
		if r >= '0' && r <= '9' {
			digits++
		} else if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r > 0x7f {
			letters++
		}
	}
	return digits > 0 && letters <= 2
}

type amountCandidate struct {
	kind  string
	text  string
	score float64
}

func extractAmountAndKind(lines []OCRLine) (string, string) {
	var cands []amountCandidate

	for _, l := range lines {
		hw := toHalfWidth(l.Text)
		baseWeight := l.Height
		if baseWeight <= 0 {
			baseWeight = 20
		}
		// Demote threshold / condition phrases like "3,000円以上お買い上げで" or "上限1,000円"
		isConditionLine := strings.Contains(l.Text, "以上") ||
			strings.Contains(l.Text, "お買い上げ") ||
			strings.Contains(l.Text, "ご購入") ||
			strings.Contains(l.Text, "につき") ||
			strings.Contains(l.Text, "※")

		isVoucherValueLine := strings.Contains(l.Text, "割引") ||
			strings.Contains(l.Text, "優待") ||
			strings.Contains(l.Text, "食事券") ||
			strings.Contains(l.Text, "商品券") ||
			strings.Contains(l.Text, "OFF") ||
			strings.Contains(l.Text, "オフ")

		bonus := 0.0
		if isVoucherValueLine {
			bonus += 25.0
		}
		if isConditionLine {
			bonus -= 40.0
		}

		// 1. Yen prefix (¥1,000)
		for _, m := range reYenPrefix.FindAllStringSubmatch(hw, -1) {
			cands = append(cands, amountCandidate{
				kind:  "amount",
				text:  m[1] + "円",
				score: baseWeight + bonus + 20.0,
			})
		}
		// 2. Yen suffix (1,000円)
		for _, m := range reYenSuffix.FindAllStringSubmatch(hw, -1) {
			// Check local context around match for "以上"
			localBonus := bonus
			if strings.Contains(hw, m[0]+"以上") {
				localBonus -= 50.0
			}
			cands = append(cands, amountCandidate{
				kind:  "amount",
				text:  m[1] + "円",
				score: baseWeight + localBonus + 18.0,
			})
		}
		// 3. Points (500pt / 500ポイント)
		for _, m := range rePointsToken.FindAllStringSubmatch(hw, -1) {
			cands = append(cands, amountCandidate{
				kind:  "points",
				text:  m[1] + "pt",
				score: baseWeight + bonus + 15.0,
			})
		}
		// 4. Ticket count (1枚 / 3回)
		for _, m := range reTicketToken.FindAllStringSubmatch(hw, -1) {
			// Ignore phrases like "1回につき" or "1枚まで" inside conditions
			if strings.Contains(hw, m[0]+"につき") || strings.Contains(hw, m[0]+"まで") || strings.Contains(hw, m[0]+"限り") {
				continue
			}
			cands = append(cands, amountCandidate{
				kind:  "ticket",
				text:  m[1] + "枚",
				score: baseWeight + bonus + 5.0,
			})
		}
	}

	if len(cands) == 0 {
		return "amount", ""
	}
	sort.SliceStable(cands, func(i, j int) bool {
		return cands[i].score > cands[j].score
	})
	return cands[0].kind, cands[0].text
}

type dateCandidate struct {
	raw        string
	normalized string
	isExpiry   bool
	isStart    bool
	lineIdx    int
}

func extractDateRange(lines []OCRLine) (validFrom string, expires string) {
	var found []dateCandidate

	for idx, l := range lines {
		hw := toHalfWidth(l.Text)
		matches := reDateAny.FindAllString(hw, -1)
		if len(matches) == 0 {
			continue
		}
		prevText := ""
		if idx > 0 {
			prevText = lines[idx-1].Text
		}
		nearExpiry := strings.Contains(l.Text, "有効期限") || strings.Contains(l.Text, "期限") ||
			strings.Contains(l.Text, "まで") || strings.Contains(l.Text, "末日") ||
			strings.Contains(prevText, "有効期限") || strings.Contains(prevText, "ご利用期限")
		nearStart := strings.Contains(l.Text, "開始") || strings.Contains(l.Text, "から") || strings.Contains(l.Text, "より")

		for mIdx, raw := range matches {
			norm, err := NormalizeDate(raw)
			if err != nil || norm == "" {
				continue
			}
			dc := dateCandidate{
				raw:        raw,
				normalized: norm,
				isExpiry:   nearExpiry,
				isStart:    nearStart,
				lineIdx:    idx,
			}
			// If a single line contains two dates (e.g. "2026年6月1日〜2026年11月30日"),
			// treat the first as start and the last as expiry.
			if len(matches) >= 2 {
				if mIdx == 0 {
					dc.isStart = true
					dc.isExpiry = false
				} else if mIdx == len(matches)-1 {
					dc.isExpiry = true
					dc.isStart = false
				}
			}
			found = append(found, dc)
		}
	}

	if len(found) == 0 {
		return "", ""
	}
	if len(found) == 1 {
		return "", found[0].raw
	}

	// Prefer explicitly labeled expiry / start dates
	for _, dc := range found {
		if dc.isExpiry {
			expires = dc.raw
		}
		if dc.isStart && validFrom == "" {
			validFrom = dc.raw
		}
	}
	if expires == "" {
		// Pick the chronologically latest date as expiry
		best := found[0]
		for _, dc := range found[1:] {
			if dc.normalized > best.normalized {
				best = dc
			}
		}
		expires = best.raw
	}
	if validFrom == "" {
		// If another earlier date exists alongside expiry, use it as valid_from
		expNorm, _ := NormalizeDate(expires)
		for _, dc := range found {
			if dc.normalized < expNorm {
				validFrom = dc.raw
				break
			}
		}
	}
	if validFrom == expires {
		validFrom = ""
	}
	return validFrom, expires
}

func extractCodeFromLines(lines []OCRLine) string {
	for _, l := range lines {
		hw := toHalfWidth(l.Text)
		if m := reCodeLabeled.FindStringSubmatch(hw); len(m) >= 2 {
			return strings.TrimSpace(m[1])
		}
	}
	return ""
}

func extractConditions(lines []OCRLine) string {
	condKeywords := []string{"※", "ご利用条件", "お釣り", "つり銭", "併用", "対象店舗", "対象外", "除く", "税込", "1回", "上限", "換金", "再発行", "以上"}
	var picked []string
	for _, l := range lines {
		for _, kw := range condKeywords {
			if strings.Contains(l.Text, kw) {
				picked = append(picked, l.Text)
				break
			}
		}
	}
	if len(picked) == 0 {
		return ""
	}
	joined := strings.Join(picked, " / ")
	runes := []rune(joined)
	if len(runes) > 300 {
		joined = string(runes[:300])
	}
	return joined
}

func guessCategory(fullText string, categories []string) string {
	if len(categories) == 0 {
		return ""
	}
	// First check exact substring match of user's category names
	for _, c := range categories {
		if c != "" && strings.Contains(fullText, c) {
			return c
		}
	}

	type catRule struct {
		keywords []string
		catHints []string
	}
	rules := []catRule{
		{keywords: []string{"食事", "飲食", "レストラン", "カフェ", "珈琲", "居酒屋", "寿司", "ラーメン", "焼肉", "ファミレス", "ダイニング", "フーズ"}, catHints: []string{"飲食", "グルメ", "食事"}},
		{keywords: []string{"鉄道", "電車", "航空", "運賃", "乗車", "JR", "JAL", "ANA", "バス"}, catHints: []string{"交通", "移動", "旅行"}},
		{keywords: []string{"スーパー", "百貨店", "ショッピング", "ドラッグ", "家電", "買物", "お買い上げ", "ストア"}, catHints: []string{"買い物", "ショッピング", "日用品"}},
		{keywords: []string{"映画", "シネマ", "カラオケ", "温泉", "ホテル", "宿泊", "レジャー", "テーマパーク"}, catHints: []string{"レジャー", "エンタメ", "旅行"}},
	}

	for _, r := range rules {
		matchedKw := false
		for _, kw := range r.keywords {
			if strings.Contains(fullText, kw) {
				matchedKw = true
				break
			}
		}
		if !matchedKw {
			continue
		}
		for _, c := range categories {
			for _, hint := range r.catHints {
				if strings.Contains(c, hint) {
					return c
				}
			}
		}
	}
	return ""
}
