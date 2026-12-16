import contextlib
import json
import sys


def load_engine():
    # Prefer modern `rapidocr` (v3+) with Japanese-dedicated recognition model
    # (japan_PP-OCRv4_rec_mobile.onnx) so Japanese kanji are never misread as Simplified Chinese.
    try:
        from rapidocr import EngineType, LangRec, ModelType, OCRVersion, RapidOCR  # type: ignore

        def factory():
            return RapidOCR(
                params={
                    "Det.engine_type": EngineType.ONNXRUNTIME,
                    "Det.ocr_version": OCRVersion.PPOCRV4,
                    "Det.model_type": ModelType.MOBILE,
                    "Rec.engine_type": EngineType.ONNXRUNTIME,
                    "Rec.ocr_version": OCRVersion.PPOCRV4,
                    "Rec.model_type": ModelType.MOBILE,
                    "Rec.lang_type": LangRec.JAPAN,
                }
            )

        return "rapidocr", "rapidocr (ja)", factory
    except Exception:
        pass

    # Fallback to legacy rapidocr_onnxruntime if present
    try:
        from rapidocr_onnxruntime import RapidOCR as LegacyRapidOCR  # type: ignore

        return "rapidocr_onnxruntime", "rapidocr_onnxruntime", LegacyRapidOCR
    except ImportError:
        return None, None, None


def box_metrics(box):
    try:
        xs = [float(p[0]) for p in box]
        ys = [float(p[1]) for p in box]
        return min(xs), min(ys), max(ys) - min(ys)
    except Exception:
        return 0.0, 0.0, 0.0


def main():
    if len(sys.argv) < 2:
        print(json.dumps({"error": "missing argument"}, ensure_ascii=False))
        sys.exit(2)

    engine_kind, engine_label, factory = load_engine()
    if factory is None:
        print(json.dumps({"ok": False, "error": "rapidocr (日本語モデル対応) がインストールされていません"}, ensure_ascii=False))
        sys.exit(3)

    if sys.argv[1] == "--check":
        print(json.dumps({"ok": True, "engine": engine_label, "lang": "ja"}, ensure_ascii=False))
        sys.exit(0)

    if sys.argv[1] == "--warmup":
        import numpy as np  # type: ignore

        with contextlib.redirect_stdout(sys.stderr):
            ocr = factory()
            dummy = np.full((48, 160, 3), 255, dtype=np.uint8)
            if engine_kind == "rapidocr":
                # Explicitly trigger lazy download & initialization of BOTH det and Japanese rec models
                ocr(dummy, use_det=True, use_cls=False, use_rec=False)
                ocr(dummy, use_det=False, use_cls=False, use_rec=True)
            else:
                ocr(dummy)
        print(json.dumps({"ok": True, "engine": engine_label, "lang": "ja", "warmup": True}, ensure_ascii=False))
        sys.exit(0)

    img_path = sys.argv[1]
    lines = []
    # Redirect any library logs to stderr so stdout stays strictly valid JSON
    with contextlib.redirect_stdout(sys.stderr):
        ocr = factory()
        out = ocr(img_path)

    if engine_kind == "rapidocr_onnxruntime":
        result = out[0] if isinstance(out, tuple) else out
        if result:
            for item in result:
                if not item or len(item) < 2:
                    continue
                box = item[0]
                text = str(item[1]).strip()
                score = float(item[2]) if len(item) >= 3 and item[2] is not None else 1.0
                if not text:
                    continue
                x, y, h = box_metrics(box)
                lines.append({"text": text, "score": round(score, 4), "x": round(x, 1), "y": round(y, 1), "height": round(h, 1)})
    else:
        # rapidocr v2+/v3+ returns RapidOCROutput with .boxes / .txts / .scores
        txts = getattr(out, "txts", None)
        boxes = getattr(out, "boxes", None)
        scores = getattr(out, "scores", None)
        if txts:
            for idx, raw_text in enumerate(txts):
                text = str(raw_text).strip()
                if not text:
                    continue
                box = boxes[idx] if boxes is not None and idx < len(boxes) else None
                score = float(scores[idx]) if scores is not None and idx < len(scores) else 1.0
                x, y, h = box_metrics(box) if box is not None else (0.0, float(idx * 20), 20.0)
                lines.append({"text": text, "score": round(score, 4), "x": round(x, 1), "y": round(y, 1), "height": round(h, 1)})

    print(json.dumps({"ok": True, "engine": engine_label, "lang": "ja", "lines": lines}, ensure_ascii=False))


if __name__ == "__main__":
    main()
