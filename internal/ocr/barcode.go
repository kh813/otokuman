package ocr

import (
	"bytes"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"strings"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/oned"
	"github.com/makiuchi-d/gozxing/qrcode"
)

type BarcodeResult struct {
	Found  bool   `json:"found"`
	Code   string `json:"code,omitempty"`
	Format string `json:"format,omitempty"`
}

// ScanBarcode detects QR codes and common 1D barcodes (Code128, EAN-13, Code39, etc.) in pure Go.
func ScanBarcode(imgBytes []byte) BarcodeResult {
	img, _, err := image.Decode(bytes.NewReader(imgBytes))
	if err != nil {
		return BarcodeResult{}
	}
	return ScanBarcodeImage(img)
}

func ScanBarcodeImage(img image.Image) BarcodeResult {
	bmp, err := gozxing.NewBinaryBitmapFromImage(img)
	if err != nil {
		return BarcodeResult{}
	}

	hints := map[gozxing.DecodeHintType]any{
		gozxing.DecodeHintType_TRY_HARDER: true,
	}

	readers := []gozxing.Reader{
		qrcode.NewQRCodeReader(),
		oned.NewCode128Reader(),
		oned.NewEAN13Reader(),
		oned.NewEAN8Reader(),
		oned.NewCode39Reader(),
		oned.NewITFReader(),
		oned.NewCodaBarReader(),
		oned.NewUPCAReader(),
	}

	for _, reader := range readers {
		if res, err := reader.Decode(bmp, hints); err == nil && res != nil {
			txt := strings.TrimSpace(res.GetText())
			if txt != "" {
				return BarcodeResult{
					Found:  true,
					Code:   txt,
					Format: normalizeBarcodeFormat(res.GetBarcodeFormat()),
				}
			}
		}
	}

	return BarcodeResult{}
}

func normalizeBarcodeFormat(f gozxing.BarcodeFormat) string {
	switch f {
	case gozxing.BarcodeFormat_QR_CODE:
		return "QR"
	case gozxing.BarcodeFormat_CODE_128:
		return "CODE128"
	case gozxing.BarcodeFormat_CODE_39:
		return "CODE39"
	case gozxing.BarcodeFormat_EAN_13:
		return "EAN13"
	case gozxing.BarcodeFormat_EAN_8:
		return "EAN8"
	case gozxing.BarcodeFormat_ITF:
		return "ITF"
	case gozxing.BarcodeFormat_CODABAR:
		return "CODABAR"
	case gozxing.BarcodeFormat_UPC_A:
		return "UPCA"
	default:
		return f.String()
	}
}
