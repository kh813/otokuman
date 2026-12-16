package ocr

import (
	"strings"
	"testing"
)

func TestNormalizeJapaneseKanjiRailwayAndVouchers(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "railway shareholder ticket simplified chinese",
			in:   "东日本旅客铁道株式会社 股东优待乘车券",
			want: "東日本旅客鉄道株式会社 株主優待乗車券",
		},
		{
			name: "railway stations and lines",
			in:   "东京驿发 经由新干线・电铁全线1回乘车",
			want: "東京駅発 経由新幹線・電鉄全線1回乗車",
		},
		{
			name: "kyujitai and traditional railway variants",
			in:   "關西電鐵株式會社 株主優待乘車券（鐵道・驛發賣・廣域區間）",
			want: "関西電鉄株式会社 株主優待乗車券（鉄道・駅発売・広域区間）",
		},
		{
			name: "voucher terms and conditions",
			in:   "换钱不可・仅限本人・营业时间内利用可・详细请确认",
			want: "換銭不可・僅限本人・営業時間内利用可・詳細請確認",
		},
		{
			name: "already clean modern Japanese stays unchanged",
			in:   "東海旅客鉄道株式会社 株主優待割引券 1枚 令和8年5月31日まで 全区間の運賃・料金が対象",
			want: "東海旅客鉄道株式会社 株主優待割引券 1枚 令和8年5月31日まで 全区間の運賃・料金が対象",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := NormalizeJapaneseKanji(tc.in)
			if got != tc.want {
				t.Fatalf("NormalizeJapaneseKanji(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestValidateAndNormalizeConvertsSimplifiedChineseFields(t *testing.T) {
	issuer := "东急电铁株式会社"
	title := "股东优待乘车券"
	amount := "1张"
	expires := "令和8年5月31日"
	cond := "电车全线利用可・换钱不可"
	cat := "交通"
	raw := &RawExtraction{
		Issuer:        &issuer,
		Title:         &title,
		Kind:          "ticket",
		AmountText:    &amount,
		ExpiresText:   &expires,
		Conditions:    &cond,
		CategoryGuess: &cat,
	}

	res := ValidateAndNormalize(raw, BarcodeResult{}, []string{"飲食", "買い物", "交通", "その他"}, "2026-12-14")
	if res.Issuer != "東急電鉄株式会社" {
		t.Fatalf("Issuer = %q, want 東急電鉄株式会社", res.Issuer)
	}
	if res.Title != "株主優待乗車券" {
		t.Fatalf("Title = %q, want 株主優待乗車券", res.Title)
	}
	if res.Conditions != "電車全線利用可・換銭不可" {
		t.Fatalf("Conditions = %q, want 電車全線利用可・換銭不可", res.Conditions)
	}
	if res.ExpiresAt != "2026-05-31" {
		t.Fatalf("ExpiresAt = %q, want 2026-05-31", res.ExpiresAt)
	}
}

func TestPromptsEnforceJapaneseKanjiOnly(t *testing.T) {
	vlmPrompt := buildPrompt([]string{"飲食", "交通"})
	if !strings.Contains(vlmPrompt, "日本の常用漢字・新字体") || !strings.Contains(vlmPrompt, "簡体字") {
		t.Fatalf("VLM prompt missing Japanese kanji enforcement: %s", vlmPrompt)
	}
	textPrompt := buildTextStructuringPrompt("株主優待乗車券", []string{"交通"})
	if !strings.Contains(textPrompt, "日本の常用漢字・新字体") || !strings.Contains(textPrompt, "簡体字") {
		t.Fatalf("text structuring prompt missing Japanese kanji enforcement: %s", textPrompt)
	}
}
