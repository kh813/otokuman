package api

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"strings"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/oned"
	"github.com/makiuchi-d/gozxing/qrcode"
)

// handleVoucherBarcode renders a crisp scannable QR or 1D barcode PNG for the store presentation view.
// Always authenticated and never cached (Cache-Control: private, no-store).
func (s *Server) handleVoucherBarcode(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "ID の形式が不正です。")
		return
	}
	v, err := s.repo.GetVoucher(r.Context(), id)
	if err != nil {
		writeRepoError(w, err)
		return
	}
	if v.Code == nil || strings.TrimSpace(*v.Code) == "" {
		writeError(w, http.StatusNotFound, "この券にはバーコード・券番号が登録されていません。")
		return
	}
	codeVal := strings.TrimSpace(*v.Code)
	format := "QR"
	if v.CodeFormat != nil && strings.TrimSpace(*v.CodeFormat) != "" {
		format = strings.ToUpper(strings.TrimSpace(*v.CodeFormat))
	}
	if qFmt := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("format"))); qFmt != "" {
		format = qFmt
	}

	var bm *gozxing.BitMatrix
	switch format {
	case "CODE128":
		bm, err = oned.NewCode128Writer().Encode(codeVal, gozxing.BarcodeFormat_CODE_128, 480, 160, nil)
	case "CODE39":
		bm, err = oned.NewCode39Writer().Encode(codeVal, gozxing.BarcodeFormat_CODE_39, 480, 160, nil)
	case "EAN13":
		bm, err = oned.NewEAN13Writer().Encode(codeVal, gozxing.BarcodeFormat_EAN_13, 480, 160, nil)
	case "EAN8":
		bm, err = oned.NewEAN8Writer().Encode(codeVal, gozxing.BarcodeFormat_EAN_8, 360, 160, nil)
	case "ITF":
		bm, err = oned.NewITFWriter().Encode(codeVal, gozxing.BarcodeFormat_ITF, 480, 160, nil)
	default:
		bm, err = qrcode.NewQRCodeWriter().Encode(codeVal, gozxing.BarcodeFormat_QR_CODE, 320, 320, nil)
	}
	if err != nil {
		// Fallback to QR if specific 1D format rejects characters
		bm, err = qrcode.NewQRCodeWriter().Encode(codeVal, gozxing.BarcodeFormat_QR_CODE, 320, 320, nil)
		if err != nil {
			writeError(w, http.StatusBadRequest, "バーコード画像の生成に失敗しました。")
			return
		}
	}

	const margin = 16
	bw, bh := bm.GetWidth(), bm.GetHeight()
	img := image.NewRGBA(image.Rect(0, 0, bw+margin*2, bh+margin*2))
	for y := 0; y < bh+margin*2; y++ {
		for x := 0; x < bw+margin*2; x++ {
			img.Set(x, y, color.White)
		}
	}
	for y := 0; y < bh; y++ {
		for x := 0; x < bw; x++ {
			if bm.Get(x, y) {
				img.Set(x+margin, y+margin, color.Black)
			}
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		writeError(w, http.StatusInternalServerError, "PNG エンコードに失敗しました。")
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}
