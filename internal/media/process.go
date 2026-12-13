package media

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

var (
	ErrUnsupportedFormat = errors.New("対応していない画像形式です（JPEG / PNG / WebP のみ対応）")
	ErrHEICNotSupported  = errors.New("HEIC形式の画像はそのまま読み込めません。JPEG形式で再撮影または変換してからアップロードしてください。")
	ErrImageTooLarge     = errors.New("画像の解像度が上限を超えています")
	ErrFileTooLarge      = errors.New("ファイルサイズが上限を超えています")
)

type ProcessedImage struct {
	JPEGBytes []byte
	SHA256    string
	Width     int
	Height    int
	Format    string
}

// DetectFormat inspects magic bytes (never file extensions) to determine image format.
func DetectFormat(data []byte) (string, error) {
	if len(data) < 12 {
		return "", ErrUnsupportedFormat
	}
	// JPEG: FF D8 FF
	if data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return "jpeg", nil
	}
	// PNG: 89 50 4E 47 0D 0A 1A 0A
	if bytes.HasPrefix(data, []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}) {
		return "png", nil
	}
	// WebP: RIFF....WEBP
	if bytes.Equal(data[0:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")) {
		return "webp", nil
	}
	// HEIC / HEIF ISO-BMFF ftyp box
	if bytes.Equal(data[4:8], []byte("ftyp")) {
		brand := string(data[8:12])
		switch brand {
		case "heic", "heix", "hevc", "hevx", "heim", "heis", "mif1", "msf1":
			return "", ErrHEICNotSupported
		}
	}
	return "", ErrUnsupportedFormat
}

// ProcessImage validates real format, guards against image bombs, corrects EXIF orientation,
// resizes longest edge to maxPx, re-encodes as clean JPEG (stripping all EXIF), and computes SHA-256.
func ProcessImage(raw []byte, maxBytes, maxPixels int64, maxPx int) (*ProcessedImage, error) {
	if maxBytes > 0 && int64(len(raw)) > maxBytes {
		return nil, fmt.Errorf("%w（上限: %d バイト）", ErrFileTooLarge, maxBytes)
	}
	if maxPixels <= 0 {
		maxPixels = 25_000_000
	}
	if maxPx <= 0 {
		maxPx = 1600
	}

	format, err := DetectFormat(raw)
	if err != nil {
		return nil, err
	}

	// Decode dimensions first to guard against decompression bombs.
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("画像ヘッダの解析に失敗しました: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxPixels || cfg.Width > 12000 || cfg.Height > 12000 {
		return nil, fmt.Errorf("%w (%dx%d)", ErrImageTooLarge, cfg.Width, cfg.Height)
	}

	orientation := 1
	if format == "jpeg" {
		orientation = readJPEGExifOrientation(raw)
	}

	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("画像のデコードに失敗しました: %w", err)
	}

	img = applyOrientation(img, orientation)
	img = resizeIfNeeded(img, maxPx)

	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 85}); err != nil {
		return nil, fmt.Errorf("JPEG 再エンコードに失敗しました: %w", err)
	}
	outBytes := out.Bytes()
	sum := sha256.Sum256(outBytes)
	bounds := img.Bounds()

	return &ProcessedImage{
		JPEGBytes: outBytes,
		SHA256:    hex.EncodeToString(sum[:]),
		Width:     bounds.Dx(),
		Height:    bounds.Dy(),
		Format:    format,
	}, nil
}

func resizeIfNeeded(src image.Image, maxPx int) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= maxPx && h <= maxPx {
		return src
	}
	var dstW, dstH int
	if w >= h {
		dstW = maxPx
		dstH = int(float64(h) * float64(maxPx) / float64(w))
	} else {
		dstH = maxPx
		dstW = int(float64(w) * float64(maxPx) / float64(h))
	}
	if dstW < 1 {
		dstW = 1
	}
	if dstH < 1 {
		dstH = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Over, nil)
	return dst
}

// applyOrientation transforms an image according to EXIF Orientation tag (1..8).
func applyOrientation(src image.Image, orient int) image.Image {
	if orient <= 1 || orient > 8 {
		return src
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()

	switch orient {
	case 2: // flip horizontal
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(w-1-x, y, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
		return dst
	case 3: // rotate 180
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(w-1-x, h-1-y, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
		return dst
	case 4: // flip vertical
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(x, h-1-y, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
		return dst
	case 5: // transpose
		dst := image.NewRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(y, x, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
		return dst
	case 6: // rotate 90 CW
		dst := image.NewRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(h-1-y, x, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
		return dst
	case 7: // transverse
		dst := image.NewRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(h-1-y, w-1-x, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
		return dst
	case 8: // rotate 270 CW (90 CCW)
		dst := image.NewRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(y, w-1-x, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
		return dst
	default:
		return src
	}
}

// readJPEGExifOrientation scans JPEG APP1 EXIF segment for TIFF tag 0x0112 (Orientation).
// Returns 1 if absent or malformed.
func readJPEGExifOrientation(data []byte) int {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return 1
	}
	pos := 2
	for pos+4 <= len(data) {
		if data[pos] != 0xFF {
			return 1
		}
		marker := data[pos+1]
		pos += 2
		if marker == 0xDA || marker == 0xD9 { // SOS or EOI
			break
		}
		if marker == 0xD8 || (marker >= 0xD0 && marker <= 0xD7) {
			continue
		}
		if pos+2 > len(data) {
			break
		}
		segLen := int(binary.BigEndian.Uint16(data[pos : pos+2]))
		if segLen < 2 || pos+segLen > len(data) {
			break
		}
		segData := data[pos+2 : pos+segLen]
		pos += segLen

		if marker == 0xE1 && len(segData) >= 14 && bytes.HasPrefix(segData, []byte("Exif\x00\x00")) {
			return parseTIFFOrientation(segData[6:])
		}
	}
	return 1
}

func parseTIFFOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return 1
	}
	var bo binary.ByteOrder
	if tiff[0] == 'I' && tiff[1] == 'I' {
		bo = binary.LittleEndian
	} else if tiff[0] == 'M' && tiff[1] == 'M' {
		bo = binary.BigEndian
	} else {
		return 1
	}
	if bo.Uint16(tiff[2:4]) != 42 {
		return 1
	}
	ifdOff := int(bo.Uint32(tiff[4:8]))
	if ifdOff < 8 || ifdOff+2 > len(tiff) {
		return 1
	}
	numEntries := int(bo.Uint16(tiff[ifdOff : ifdOff+2]))
	off := ifdOff + 2
	for i := 0; i < numEntries; i++ {
		if off+12 > len(tiff) {
			break
		}
		tag := bo.Uint16(tiff[off : off+2])
		typ := bo.Uint16(tiff[off+2 : off+4])
		count := bo.Uint32(tiff[off+4 : off+8])
		if tag == 0x0112 && typ == 3 && count == 1 {
			val := int(bo.Uint16(tiff[off+8 : off+10]))
			if val >= 1 && val <= 8 {
				return val
			}
			return 1
		}
		off += 12
	}
	return 1
}
