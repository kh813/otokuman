#!/usr/bin/env bash
# otokuman-ctl.sh
# otokuman macOS / Linux 管理・ポータブル Python RapidOCR 環境構築スクリプト
# Go バイナリと同じ INSTALL_DIR 配下に専用 venv (INSTALL_DIR/venv) と RapidOCR (日本語専用モデル) を自動構築します。
set -euo pipefail

SCRIPT_VERSION="v0.1.5"
PY_STANDALONE_TAG="20261211"
PY_STANDALONE_VER="3.12.16"
PY_RELEASE_BASE="https://github.com/astral-sh/python-build-standalone/releases/download/${PY_STANDALONE_TAG}"

resolve_script_dir() {
  local src="$1"
  while [ -L "$src" ]; do
    local dir
    dir="$(cd -P "$(dirname "$src")" && pwd)"
    src="$(readlink "$src")"
    case "$src" in
      /*) ;;
      *) src="$dir/$src" ;;
    esac
  done
  cd -P "$(dirname "$src")" && pwd
}

resolve_default_data_dir() {
  if [ -n "${OTOKUMAN_DATA_DIR:-}" ]; then
    printf '%s' "$OTOKUMAN_DATA_DIR"
    return
  fi
  if [ -n "${XDG_DATA_HOME:-}" ]; then
    printf '%s/otokuman' "$XDG_DATA_HOME"
    return
  fi
  case "$(uname -s)" in
    Darwin) printf '%s/Library/Application Support/otokuman' "$HOME" ;;
    *)      printf '%s/.local/share/otokuman' "$HOME" ;;
  esac
}

SCRIPT_DIR="$(resolve_script_dir "$0")"
DEFAULT_INSTALL_DIR="${OTOKUMAN_INSTALL_DIR:-$SCRIPT_DIR}"
DEFAULT_DATA_DIR="$(resolve_default_data_dir)"

INSTALL_DIR="$DEFAULT_INSTALL_DIR"
DATA_DIR="$DEFAULT_DATA_DIR"
SETUP_RAPIDOCR=0
SETUP_OCR=0
SKIP_OLLAMA=0
SKIP_SERVICE=0
DRY_RUN=0
SHOW_STATUS=0
SHOW_VERSION=0
SHOW_HELP=0
OCR_MODEL=""

usage() {
  cat << EOF

otokuman otokuman-ctl.sh ($SCRIPT_VERSION) 有効なオプション一覧 (macOS / Linux):
  --setup-rapidocr        Go バイナリと同じディレクトリにポータブル Python + venv + RapidOCR (日本語専用モデル) を導入
  --setup-ocr             Ollama 推奨モデルの設定ガイド・導入
  --ocr-model <名前>      併用する Ollama テキスト分析モデル名を指定 (例: qwen2.5:3b)
  --skip-ollama           Ollama モデル取得をスキップ（RapidOCR 単体で導入）
  --skip-service          サービス再起動をスキップ
  --install-dir <パス>    Go バイナリおよびポータブル Python の配置先 (既定: $DEFAULT_INSTALL_DIR)
  --data-dir <パス>       設定・DB・画像ディレクトリ (既定: $DEFAULT_DATA_DIR)
  --status                現在の配置・Python・OCR 設定状態を表示
  --version               otokuman-ctl.sh と otokuman バイナリのバージョンを表示
  --dry-run               変更を行わず実行予定内容のみ表示
  --help                  このヘルプを表示

EOF
}

fail_opt() {
  printf '【エラー】(otokuman-ctl.sh %s) %s\n' "$SCRIPT_VERSION" "$1" >&2
  usage >&2
  exit 2
}

log_info() {
  printf '[%s] [INFO] %s\n' "$(date '+%Y-%m-%dT%H:%M:%S%z')" "$1"
}

log_warn() {
  printf '[%s] [WARN] %s\n' "$(date '+%Y-%m-%dT%H:%M:%S%z')" "$1" >&2
}

download_with_progress() {
  local url="$1" out="$2" label="${3:-downloading}"
  if [ -t 2 ]; then
    printf '  -> %s\n' "$label" >&2
    curl -fL --progress-bar --connect-timeout 30 --speed-limit 1024 --speed-time 60 --retry 3 --retry-delay 5 -o "$out" "$url"
  else
    curl -fsSL --connect-timeout 30 --speed-limit 1024 --speed-time 60 --retry 3 --retry-delay 5 -o "$out" "$url"
  fi
}

while [ $# -gt 0 ]; do
  case "$1" in
    --setup-rapidocr|setup-rapidocr)
      SETUP_RAPIDOCR=1
      shift
      ;;
    --setup-ocr|setup-ocr)
      SETUP_OCR=1
      shift
      ;;
    --skip-ollama)
      SKIP_OLLAMA=1
      shift
      ;;
    --skip-service)
      SKIP_SERVICE=1
      shift
      ;;
    --dry-run|--whatif|-WhatIf)
      DRY_RUN=1
      shift
      ;;
    --status|status)
      SHOW_STATUS=1
      shift
      ;;
    --version|version)
      SHOW_VERSION=1
      shift
      ;;
    --help|-h|help)
      SHOW_HELP=1
      shift
      ;;
    --install-dir)
      if [ $# -lt 2 ] || [ -z "${2:-}" ]; then
        fail_opt "--install-dir の後にパスを指定してください。"
      fi
      INSTALL_DIR="$2"
      shift 2
      ;;
    --data-dir)
      if [ $# -lt 2 ] || [ -z "${2:-}" ]; then
        fail_opt "--data-dir の後にパスを指定してください。"
      fi
      DATA_DIR="$2"
      shift 2
      ;;
    --ocr-model)
      if [ $# -lt 2 ] || [ -z "${2:-}" ]; then
        fail_opt "--ocr-model の後にモデル名を指定してください。"
      fi
      OCR_MODEL="$2"
      shift 2
      ;;
    *)
      fail_opt "無効なオプションまたは不明な引数が指定されました: $1"
      ;;
  esac
done

# Validate conflicting combinations
if [ "$SETUP_RAPIDOCR" -eq 1 ] && [ "$SETUP_OCR" -eq 1 ]; then
  fail_opt "--setup-rapidocr と --setup-ocr は同時に指定できません。"
fi
if [ "$SHOW_STATUS" -eq 1 ] && { [ "$SETUP_RAPIDOCR" -eq 1 ] || [ "$SETUP_OCR" -eq 1 ]; }; then
  fail_opt "--status と --setup-rapidocr / --setup-ocr は同時に指定できません。"
fi
if [ "$SKIP_OLLAMA" -eq 1 ] && { [ "$SETUP_OCR" -eq 1 ] || [ -n "$OCR_MODEL" ]; }; then
  fail_opt "--skip-ollama と --setup-ocr / --ocr-model は同時に指定できません。"
fi

if [ "$SHOW_HELP" -eq 1 ]; then
  usage
  exit 0
fi

if [ "$SHOW_VERSION" -eq 1 ]; then
  echo "otokuman-ctl.sh : $SCRIPT_VERSION"
  if [ -x "$INSTALL_DIR/otokuman" ]; then
    echo "otokuman : $("$INSTALL_DIR/otokuman" version 2>/dev/null || echo '(取得失敗)')"
  else
    echo "otokuman : (未導入: $INSTALL_DIR/otokuman)"
  fi
  exit 0
fi

if [ "$SHOW_STATUS" -eq 1 ]; then
  echo "---------------- otokuman 環境状況 (otokuman-ctl.sh $SCRIPT_VERSION) ----------------"
  echo "  INSTALL_DIR     : $INSTALL_DIR"
  echo "  DATA_DIR        : $DATA_DIR"
  echo "  ポータブルPython : $([ -x "$INSTALL_DIR/python/bin/python3" ] && echo "導入済 ($INSTALL_DIR/python/bin/python3)" || echo "未導入")"
  echo "  アプリ venv      : $([ -x "$INSTALL_DIR/venv/bin/python3" ] && echo "導入済 ($INSTALL_DIR/venv/bin/python3)" || echo "未導入")"
  echo "  config.yaml     : $([ -f "$DATA_DIR/config.yaml" ] && echo "存在 ($DATA_DIR/config.yaml)" || echo "未作成")"
  echo "------------------------------------------------------------------------------"
  exit 0
fi

resolve_standalone_asset() {
  local os_name arch_name triple
  os_name="$(uname -s)"
  arch_name="$(uname -m)"
  case "${os_name}:${arch_name}" in
    Darwin:arm64)          triple="aarch64-apple-darwin" ;;
    Darwin:x86_64)         triple="x86_64-apple-darwin" ;;
    Linux:x86_64|Linux:amd64)  triple="x86_64-unknown-linux-gnu" ;;
    Linux:aarch64|Linux:arm64) triple="aarch64-unknown-linux-gnu" ;;
    *)
      echo "未対応の OS/アーキテクチャです: ${os_name}/${arch_name}" >&2
      return 1
      ;;
  esac
  printf 'cpython-%s+%s-%s-install_only_stripped.tar.gz' "$PY_STANDALONE_VER" "$PY_STANDALONE_TAG" "$triple"
}

sha256_file() {
  local target="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$target" | awk '{print tolower($1)}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$target" | awk '{print tolower($1)}'
  else
    echo "sha256sum または shasum が見つかりません" >&2
    return 1
  fi
}

update_config_rapidocr() {
  local cfg_path="$1"
  local venv_py="$2"
  local py_exec="$3"
  "$py_exec" - "$cfg_path" "$venv_py" << 'PY'
import re, sys

cfg_path, venv_py = sys.argv[1], sys.argv[2]
with open(cfg_path, "r", encoding="utf-8") as f:
    lines = f.read().splitlines()

# Detect canonical child indentation of the ocr: section (handles 2-space, 4-space yaml.v3, or misaligned files)
def detect_ocr_indent(ls):
    in_ocr = False
    anchor = ""
    prov = ""
    first = ""
    for line in ls:
        if re.match(r"^[A-Za-z0-9_]+:", line):
            if in_ocr:
                break
            in_ocr = bool(re.match(r"^ocr:\s*$", line))
            continue
        if not in_ocr or re.match(r"^\s*(#.*)?$", line):
            continue
        m = re.match(r"^([ \t]+)([A-Za-z0-9_]+)\s*:", line)
        if m:
            ind, key = m.group(1), m.group(2)
            if not first:
                first = ind
            if key in ("base_url", "timeout_sec", "max_image_px", "keep_alive", "rate_limit_per_min", "save_raw_text"):
                anchor = ind
                break
            if key == "provider" and not prov:
                prov = ind
    return anchor or prov or first or "  "

ocr_indent = detect_ocr_indent(lines)
out = []
in_ocr = False
found_ocr = False
set_prov = False
set_py = False
py_val = "'" + venv_py.replace("'", "''") + "'"

for line in lines:
    if re.match(r"^[A-Za-z0-9_]+:", line):
        if in_ocr:
            if not set_prov:
                out.append(f"{ocr_indent}provider: rapidocr")
                set_prov = True
            if not set_py:
                out.append(f"{ocr_indent}python_bin: {py_val}")
                set_py = True
        in_ocr = bool(re.match(r"^ocr:\s*$", line))
        if in_ocr:
            found_ocr = True
        out.append(line)
        continue
    if in_ocr and not set_prov and re.match(r"^\s*provider:\s*.*$", line):
        out.append(f"{ocr_indent}provider: rapidocr")
        set_prov = True
    elif in_ocr and not set_py and re.match(r"^\s*python_bin:\s*.*$", line):
        out.append(f"{ocr_indent}python_bin: {py_val}")
        set_py = True
    elif in_ocr and re.match(r"^([ \t]+)([A-Za-z0-9_]+\s*:.*)$", line):
        m = re.match(r"^([ \t]+)([A-Za-z0-9_]+\s*:.*)$", line)
        out.append(f"{ocr_indent}{m.group(2)}")
    else:
        out.append(line)

if in_ocr:
    if not set_prov:
        out.append(f"{ocr_indent}provider: rapidocr")
    if not set_py:
        out.append(f"{ocr_indent}python_bin: {py_val}")
if not found_ocr:
    out.extend(["", "ocr:", "  provider: rapidocr", f"  python_bin: {py_val}"])

with open(cfg_path, "w", encoding="utf-8", newline="\n") as f:
    f.write("\n".join(out) + "\n")
PY
}

find_usable_system_python() {
  local cand
  for cand in python3.12 python3.11 python3.10 python3.13 python3; do
    if command -v "$cand" >/dev/null 2>&1; then
      local py_path
      py_path="$(command -v "$cand")"
      # Require Python 3.9..3.13 with working venv & ensurepip (macOS/Linux default Python reuse)
      if "$py_path" -c 'import sys, venv, ensurepip; assert (3, 9) <= sys.version_info[:2] <= (3, 13)' >/dev/null 2>&1; then
        printf '%s' "$py_path"
        return 0
      fi
    fi
  done
  return 1
}

setup_rapidocr() {
  local asset url_tar url_sums tmp_dir tar_path sums_path expected_hash actual_hash
  local portable_py="$INSTALL_DIR/python/bin/python3"
  local venv_dir="$INSTALL_DIR/venv"
  local venv_py="$venv_dir/bin/python3"
  local cfg_path="$DATA_DIR/config.yaml"
  local base_py=""

  log_info "専用 venv ($venv_dir) + RapidOCR (日本語専用モデル) を Go バイナリと同階層 ($INSTALL_DIR) へセットアップします..."
  if [ "$DRY_RUN" -eq 1 ]; then
    echo "DryRun: 既存 Python 3（またはポータブル Python）を用いて $venv_dir に rapidocr + onnxruntime (日本語専用モデル) をインストールし、$cfg_path を更新します。"
    return 0
  fi

  mkdir -p "$INSTALL_DIR" "$DATA_DIR"

  # On macOS / Linux, reuse an installed system Python 3 (3.9-3.13 with venv+ensurepip) when available;
  # otherwise automatically fall back to downloading standalone portable Python into INSTALL_DIR/python.
  log_info "[1/5] Python 環境と専用 venv ($venv_dir) を確認・準備します..."
  if [ -x "$venv_py" ]; then
    log_info "既存の専用 venv を利用します: $venv_py"
  else
    if base_py="$(find_usable_system_python)"; then
      log_info "システム導入済みの Python を活用します: $base_py"
    elif [ -x "$portable_py" ]; then
      base_py="$portable_py"
      log_info "ポータブル Python を利用します: $portable_py"
    else
      asset="$(resolve_standalone_asset)"
      url_tar="${PY_RELEASE_BASE}/${asset/+/%2B}"
      url_sums="${PY_RELEASE_BASE}/SHA256SUMS"
      tmp_dir="$(mktemp -d "${TMPDIR:-/tmp}/otokuman-py.XXXXXX")"
      trap 'rm -rf "${tmp_dir:-}"' RETURN
      tar_path="$tmp_dir/$asset"
      sums_path="$tmp_dir/SHA256SUMS"

      log_info "利用可能なシステム Python がないためポータブル Python ($PY_STANDALONE_VER) をダウンロードします ($asset)..."
      download_with_progress "$url_sums" "$sums_path" "SHA256SUMS"
      download_with_progress "$url_tar" "$tar_path" "ポータブル Python ($asset)"

      expected_hash="$(awk -v f="$asset" '$2 == f {print tolower($1); exit}' "$sums_path")"
      if [ -z "$expected_hash" ]; then
        echo "SHA256SUMS に $asset のハッシュが見つかりません。" >&2
        return 1
      fi
      actual_hash="$(sha256_file "$tar_path")"
      if [ "$actual_hash" != "$expected_hash" ]; then
        echo "SHA-256 チェックサムが一致しません (expected=$expected_hash actual=$actual_hash)" >&2
        return 1
      fi
      log_info "SHA-256 検証 OK ($asset)"

      rm -rf "$INSTALL_DIR/python"
      tar -xzf "$tar_path" -C "$INSTALL_DIR"
      if [ ! -x "$portable_py" ]; then
        echo "ポータブル Python の展開後に $portable_py が見つかりません。" >&2
        return 1
      fi
      base_py="$portable_py"
      log_info "ポータブル Python を展開しました: $portable_py"
    fi

    log_info "[2/5] 専用 venv ($venv_dir) を作成します..."
    "$base_py" -m venv "$venv_dir"
  fi

  log_info "[3/5] rapidocr + onnxruntime (日本語モデル対応) をダウンロード・インストールします..."
  local pip_prog="off"
  [ -t 2 ] && pip_prog="on"
  "$venv_py" -m pip install --no-cache-dir --upgrade --prefer-binary --timeout 60 --retries 3 --disable-pip-version-check --progress-bar "$pip_prog" rapidocr onnxruntime

  log_info "[4/5] RapidOCR 日本語専用モデル (japan_PP-OCRv4_rec_mobile) の取得と実動作を確認します..."
  "$venv_py" -X utf8 - <<'PYEOF' | grep -q "RAPIDOCR_JA_OK"
import numpy as np
from rapidocr import EngineType, LangRec, ModelType, OCRVersion, RapidOCR

eng = RapidOCR(params={
    "Det.engine_type": EngineType.ONNXRUNTIME,
    "Det.ocr_version": OCRVersion.PPOCRV4,
    "Det.model_type": ModelType.MOBILE,
    "Rec.engine_type": EngineType.ONNXRUNTIME,
    "Rec.ocr_version": OCRVersion.PPOCRV4,
    "Rec.model_type": ModelType.MOBILE,
    "Rec.lang_type": LangRec.JAPAN,
})
dummy = np.full((48, 160, 3), 255, dtype=np.uint8)
eng(dummy, use_det=True, use_cls=False, use_rec=False)
eng(dummy, use_det=False, use_cls=False, use_rec=True)
print("RAPIDOCR_JA_OK")
PYEOF
  log_info "RapidOCR (日本語専用モデル) 動作確認 OK"

  log_info "[5/5] config.yaml と連携モデルを設定します..."

  if [ ! -f "$cfg_path" ] && [ -x "$INSTALL_DIR/otokuman" ]; then
    OTOKUMAN_INSTALL_DIR="$INSTALL_DIR" OTOKUMAN_DATA_DIR="$DATA_DIR" "$INSTALL_DIR/otokuman" check >/dev/null 2>&1 || true
  fi
  if [ -f "$cfg_path" ]; then
    update_config_rapidocr "$cfg_path" "$venv_py" "$venv_py"
    log_info "config.yaml ($cfg_path) の ocr.provider=rapidocr, ocr.python_bin=$venv_py を設定しました。"
  fi

  if [ "$SKIP_OLLAMA" -eq 0 ] && command -v ollama >/dev/null 2>&1; then
    local model_to_pull="${OCR_MODEL:-qwen2.5:3b}"
    log_info "Ollama が検出されました。軽量テキスト分析モデル '$model_to_pull' を確認します..."
    if ollama pull "$model_to_pull"; then
      log_info "Ollama モデル '$model_to_pull' の取得が完了しました。"
    else
      log_warn "ollama pull $model_to_pull に失敗しました（RapidOCR + ルール解析でそのまま動作します）。"
    fi
  fi

  log_info "RapidOCR セットアップが完了しました。"
}

if [ "$SETUP_RAPIDOCR" -eq 1 ]; then
  setup_rapidocr
  exit 0
fi

# Default behavior when invoked without specific subcommand: setup RapidOCR
setup_rapidocr
exit 0
