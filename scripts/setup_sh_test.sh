#!/usr/bin/env bash
# scripts/setup_sh_test.sh
# End-to-end & CLI argument test suite for otokuman-ctl.sh (macOS & Linux)
# Verifies:
#   1. Invalid options / typos / conflicting flags are strictly rejected (exit 2)
#   2. --help / --version / --status / --dry-run work cleanly
#   3. Real E2E (--setup-rapidocr --skip-ollama --skip-service) downloads portable standalone Python
#      into INSTALL_DIR/python, creates INSTALL_DIR/ocr-venv, installs rapidocr-onnxruntime,
#      updates DATA_DIR/config.yaml, runs actual RapidOCR inference on a generated voucher image,
#      and verifies the built Go binary (`otokuman check`) reports OCR OK!
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
SETUP_SH="$REPO_ROOT/otokuman-ctl.sh"
OTOKUMAN_BIN="${1:-$REPO_ROOT/bin/otokuman}"

PASSED=0
FAILED=0
FAILURES=()

pass() {
  PASSED=$((PASSED + 1))
  printf '  [PASS] %s\n' "$1"
}

fail() {
  FAILED=$((FAILED + 1))
  FAILURES+=("$1")
  printf '  [FAIL] %s\n' "$1" >&2
}

assert_eq() {
  local expected="$1" actual="$2" msg="$3"
  if [ "$expected" = "$actual" ]; then
    pass "$msg"
  else
    fail "$msg (expected='$expected', actual='$actual')"
  fi
}

assert_contains() {
  local haystack="$1" needle="$2" msg="$3"
  if printf '%s' "$haystack" | grep -Fq -- "$needle"; then
    pass "$msg"
  else
    fail "$msg (missing '$needle')"
  fi
}

run_expect_nonzero() {
  local label="$1"
  shift
  set +e
  local out
  out="$("$SETUP_SH" "$@" 2>&1)"
  local code=$?
  set -e
  if [ "$code" -ne 0 ]; then
    pass "$label (exit=$code)"
  else
    fail "$label (expected non-zero exit, got 0: $out)"
  fi
}

echo "============================================================"
echo "otokuman-ctl.sh 自動テストスイートを開始します ($(uname -s)/$(uname -m))"
echo "対象: $SETUP_SH"
echo "============================================================"

if [ ! -f "$SETUP_SH" ]; then
  fail "otokuman-ctl.sh が存在しません"
  exit 1
fi
bash -n "$SETUP_SH" && pass "otokuman-ctl.sh bash -n 構文チェック" || fail "otokuman-ctl.sh bash -n 構文エラー"

INSTALL_SH="$REPO_ROOT/install.sh"
if [ -f "$INSTALL_SH" ]; then
  bash -n "$INSTALL_SH" && pass "install.sh bash -n 構文チェック" || fail "install.sh bash -n 構文エラー"
  INST_HELP="$("$INSTALL_SH" --help 2>&1)"
  assert_contains "$INST_HELP" "/opt/otokuman" "install.sh --help が既定 /opt/otokuman を案内すること"
  INST_DRY="$("$INSTALL_SH" --dry-run --dir /opt/otokuman 2>&1)"
  assert_contains "$INST_DRY" "/opt/otokuman" "install.sh --dry-run が /opt/otokuman への展開計画を表示すること"
else
  fail "install.sh が存在しません"
fi

echo ""
echo "[1] 無効オプション・スペルミス・矛盾組み合わせの拒否テスト"
run_expect_nonzero "不明オプション (--invalid-opt)" --invalid-opt
run_expect_nonzero "スペルミス (--setup-rapdocr)" --setup-rapdocr
run_expect_nonzero "不明な位置引数 (strayarg)" strayarg
run_expect_nonzero "矛盾: --setup-rapidocr --setup-ocr" --setup-rapidocr --setup-ocr
run_expect_nonzero "矛盾: --status --setup-rapidocr" --status --setup-rapidocr
run_expect_nonzero "値欠落: --install-dir" --install-dir
run_expect_nonzero "値欠落: --data-dir" --data-dir

TMP_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/otokuman-sh-test.XXXXXX")"
trap 'rm -rf "$TMP_ROOT"' EXIT
TMP_INSTALL="$TMP_ROOT/install-otokuman"
TMP_DATA="$TMP_ROOT/data-otokuman"
mkdir -p "$TMP_INSTALL" "$TMP_DATA"

echo ""
echo "[2] 読み取り専用コマンド (--help / --version / --status / --dry-run)"
HELP_OUT="$("$SETUP_SH" --help 2>&1)"
assert_contains "$HELP_OUT" "--setup-rapidocr" "--help に --setup-rapidocr の説明があること"

VER_OUT="$("$SETUP_SH" --version --install-dir "$TMP_INSTALL" --data-dir "$TMP_DATA" 2>&1)"
assert_contains "$VER_OUT" "otokuman-ctl.sh" "--version が otokuman-ctl.sh バージョンを表示すること"

STATUS_OUT="$("$SETUP_SH" --status --install-dir "$TMP_INSTALL" --data-dir "$TMP_DATA" 2>&1)"
assert_contains "$STATUS_OUT" "INSTALL_DIR" "--status が環境情報を表示すること"

# Verify symlink invocation resolves real INSTALL_DIR (e.g. /usr/local/bin/otokuman-ctl -> /opt/otokuman/otokuman-ctl.sh)
SYM_TARGET_DIR="$TMP_ROOT/opt-otokuman"
SYM_BIN_DIR="$TMP_ROOT/usr-local-bin"
mkdir -p "$SYM_TARGET_DIR" "$SYM_BIN_DIR"
cp "$SETUP_SH" "$SYM_TARGET_DIR/otokuman-ctl.sh"
chmod +x "$SYM_TARGET_DIR/otokuman-ctl.sh"
ln -s "$SYM_TARGET_DIR/otokuman-ctl.sh" "$SYM_BIN_DIR/otokuman-ctl"
SYM_STATUS="$(OTOKUMAN_INSTALL_DIR="" "$SYM_BIN_DIR/otokuman-ctl" --status --data-dir "$TMP_DATA" 2>&1)"
SYM_TARGET_REAL="$(cd -P "$SYM_TARGET_DIR" && pwd)"
assert_contains "$SYM_STATUS" "INSTALL_DIR     : $SYM_TARGET_REAL" "シンボリックリンク経由の実行でも実体フォルダを INSTALL_DIR として解決すること"

DRY_OUT="$("$SETUP_SH" --setup-rapidocr --skip-ollama --skip-service --dry-run --install-dir "$TMP_INSTALL" --data-dir "$TMP_DATA" 2>&1)"
assert_contains "$DRY_OUT" "rapidocr-onnxruntime" "--setup-rapidocr --dry-run が RapidOCR 導入計画を表示すること"
if [ ! -d "$TMP_INSTALL/python" ]; then
  pass "--dry-run では INSTALL_DIR/python を作成しないこと"
else
  fail "--dry-run なのに INSTALL_DIR/python が作成された"
fi

echo ""
echo "[3] 実機 E2E テスト: ポータブル Python ダウンロード -> INSTALL_DIR/python 展開 -> INSTALL_DIR/ocr-venv -> rapidocr-onnxruntime -> 実画像 OCR -> Go バイナリ check"
if [ -x "$OTOKUMAN_BIN" ]; then
  cp "$OTOKUMAN_BIN" "$TMP_INSTALL/otokuman"
  chmod +x "$TMP_INSTALL/otokuman"
fi

# Seed a minimal config.yaml so otokuman-ctl.sh updates it
cat > "$TMP_DATA/config.yaml" << 'EOF'
server:
  listen: "127.0.0.1:18080"
auth:
  mode: none
ocr:
  provider: ollama
  base_url: "http://127.0.0.1:11434"
  model: ""
  python_bin: ""
timezone: "Asia/Tokyo"
EOF

E2E_OUT="$("$SETUP_SH" --setup-rapidocr --skip-ollama --skip-service --install-dir "$TMP_INSTALL" --data-dir "$TMP_DATA" 2>&1)" || {
  echo "$E2E_OUT" >&2
  fail "otokuman-ctl.sh --setup-rapidocr 実機 E2E が失敗しました"
}

# Verify venv exists inside INSTALL_DIR/venv/bin/python3 (same directory as Go binary!)
VENV_PY="$TMP_INSTALL/venv/bin/python3"
if [ -x "$VENV_PY" ]; then
  pass "専用 venv が INSTALL_DIR/venv/bin/python3 に作成されていること"
else
  fail "INSTALL_DIR/venv/bin/python3 が見つかりません"
fi

# Verify config.yaml updated to provider: rapidocr and python_bin pointing into INSTALL_DIR/venv
CFG_TEXT="$(cat "$TMP_DATA/config.yaml")"
assert_contains "$CFG_TEXT" "provider: rapidocr" "config.yaml の ocr.provider が rapidocr に更新されていること"
assert_contains "$CFG_TEXT" "$VENV_PY" "config.yaml の ocr.python_bin が INSTALL_DIR/venv を指していること"

# Verify rapidocr_extract.py works end-to-end on a real image generated by Python PIL/struct
TEST_IMG="$TMP_ROOT/test_voucher.png"
"$VENV_PY" - "$TEST_IMG" << 'PY'
import struct, zlib, sys
# Create a valid 200x80 white PNG image (no external deps needed)
w, h = 200, 80
raw = b"".join(b"\x00" + b"\xff\xff\xff" * w for _ in range(h))
def chunk(t, d):
    return struct.pack(">I", len(d)) + t + d + struct.pack(">I", zlib.crc32(t + d) & 0xffffffff)
png = b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", w, h, 8, 2, 0, 0, 0)) + chunk(b"IDAT", zlib.compress(raw)) + chunk(b"IEND", b"")
with open(sys.argv[1], "wb") as f:
    f.write(png)
PY

CHK_JSON="$("$VENV_PY" -X utf8 "$REPO_ROOT/internal/ocr/rapidocr_extract.py" --check)"
assert_contains "$CHK_JSON" '"ok": true' "rapidocr_extract.py --check が ok: true を返すこと"

INF_JSON="$("$VENV_PY" -X utf8 "$REPO_ROOT/internal/ocr/rapidocr_extract.py" "$TEST_IMG")"
assert_contains "$INF_JSON" '"ok": true' "rapidocr_extract.py が実画像に対して推論成功 (ok: true) を返すこと"

# Verify Go binary (`otokuman check`) recognizes RapidOCR automatically from INSTALL_DIR/venv!
if [ -x "$TMP_INSTALL/otokuman" ]; then
  GO_CHK="$(OTOKUMAN_INSTALL_DIR="$TMP_INSTALL" OTOKUMAN_DATA_DIR="$TMP_DATA" "$TMP_INSTALL/otokuman" check 2>&1)" || true
  assert_contains "$GO_CHK" "[OK] OCR" "Go バイナリ (otokuman check) がポータブル RapidOCR を [OK] と認識すること"
  assert_contains "$GO_CHK" "rapidocr_onnxruntime" "Go バイナリ (otokuman check) が rapidocr_onnxruntime を検出すること"

  # Regression test: 4-space indented YAML (without python_bin) AND misaligned 2-space python_bin inside 4-space ocr:
  TMP_DATA_4SP="$TMP_ROOT/data-4space"
  mkdir -p "$TMP_DATA_4SP"
  cat > "$TMP_DATA_4SP/config.yaml" << 'EOF'
server:
    listen: 127.0.0.1:18080
auth:
    mode: none
ocr:
    provider: ollama
    base_url: http://127.0.0.1:11434
    model: ""
    timeout_sec: 120
    max_image_px: 1600
    keep_alive: 5m
    rate_limit_per_min: 10
upload:
    max_bytes: 10485760
timezone: Asia/Tokyo
EOF
  "$SETUP_SH" --setup-rapidocr --skip-ollama --skip-service --install-dir "$TMP_INSTALL" --data-dir "$TMP_DATA_4SP" >/dev/null 2>&1
  CFG_4SP="$(cat "$TMP_DATA_4SP/config.yaml")"
  assert_contains "$CFG_4SP" "    provider: rapidocr" "4スペース YAML: provider が 4 スペースインデントを維持すること"
  assert_contains "$CFG_4SP" "    python_bin: '$VENV_PY'" "4スペース YAML: 追記された python_bin が 4 スペースインデントになること"
  GO_CHK_4SP="$(OTOKUMAN_INSTALL_DIR="$TMP_INSTALL" OTOKUMAN_DATA_DIR="$TMP_DATA_4SP" "$TMP_INSTALL/otokuman" check 2>&1)" || true
  assert_contains "$GO_CHK_4SP" "[OK] OCR" "4スペース YAML 更新後も otokuman check が [OK] OCR を返すこと"

  # Already-broken YAML (2-space python_bin inside 4-space ocr: block)
  cat > "$TMP_DATA_4SP/config.yaml" << 'EOF'
server:
    listen: 127.0.0.1:18080
auth:
    mode: none
ocr:
    provider: rapidocr
    base_url: http://127.0.0.1:11434
    model: "qwen2.5:3b"
    timeout_sec: 120
    max_image_px: 1600
    keep_alive: 5m
    rate_limit_per_min: 10
  python_bin: '/stale/path/python3'
upload:
    max_bytes: 10485760
timezone: Asia/Tokyo
EOF
  "$SETUP_SH" --setup-rapidocr --skip-ollama --skip-service --install-dir "$TMP_INSTALL" --data-dir "$TMP_DATA_4SP" >/dev/null 2>&1
  GO_CHK_BROKEN="$(OTOKUMAN_INSTALL_DIR="$TMP_INSTALL" OTOKUMAN_DATA_DIR="$TMP_DATA_4SP" "$TMP_INSTALL/otokuman" check 2>&1)" || true
  assert_contains "$GO_CHK_BROKEN" "[OK] OCR" "不整合インデントの config.yaml も otokuman-ctl.sh が自動修復し otokuman check が [OK] OCR を返すこと"
fi

echo ""
echo "============================================================"
echo "otokuman-ctl.sh テスト結果: PASS=$PASSED / FAIL=$FAILED"
echo "============================================================"
if [ "$FAILED" -gt 0 ]; then
  for f in "${FAILURES[@]}"; do
    printf '  - %s\n' "$f" >&2
  done
  exit 1
fi
exit 0
