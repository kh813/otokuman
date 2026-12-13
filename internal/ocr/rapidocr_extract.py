import contextlib
import json
import sys


def load_engine():
    try:
        from rapidocr_onnxruntime import RapidOCR  # type: ignore
        return "rapidocr_onnxruntime", RapidOCR
    except ImportError:
        pass
    try:
        from rapidocr import RapidOCR  # type: ignore
        return "rapidocr", RapidOCR
    except ImportError:
        return None, None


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

    engine_name, cls = load_engine()
    if cls is None:
        print(json.dumps({"ok": False, "error": "rapidocr_onnxruntime がインストールされていません"}, ensure_ascii=False))
        sys.exit(3)

    if sys.argv[1] == "--check":
        print(json.dumps({"ok": True, "engine": engine_name}, ensure_ascii=False))
        sys.exit(0)

    img_path = sys.argv[1]
    lines = []
    # Redirect any library logs to stderr so stdout stays strictly valid JSON
    with contextlib.redirect_stdout(sys.stderr):
        ocr = cls()
        out = ocr(img_path)

    if engine_name == "rapidocr_onnxruntime":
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
        # rapidocr v2+ returns RapidOCROutput with .boxes / .txts / .scores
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

    print(json.dumps({"ok": True, "engine": engine_name, "lines": lines}, ensure_ascii=False))


if __name__ == "__main__":
    main()
