#!/usr/bin/env bash
# install.sh — otokuman macOS / Linux ワンライナーインストーラ
# Downloads フォルダにゴミを残さず、/tmp で検証して単一デプロイ先（既定: /opt/otokuman）へ直接配置します。
#
# 使用例:
#   curl -fsSL https://raw.githubusercontent.com/kh813/otokuman/main/install.sh | bash
#   curl -fsSL https://raw.githubusercontent.com/kh813/otokuman/main/install.sh | bash -s -- --dir ~/otokuman
set -euo pipefail

REPO="kh813/otokuman"
INSTALL_DIR="/opt/otokuman"
DATA_DIR=""
TARGET_VERSION=""
BIN_DIR=""
NO_SYMLINK=0
SETUP_RAPIDOCR=0
SKIP_OLLAMA=0
DRY_RUN=0

usage() {
  cat << EOF
otokuman ワンライナーインストーラ (macOS / Linux)

オプション:
  --dir, --install-dir <パス>  デプロイ先フォルダ (既定: /opt/otokuman)
  --data-dir <パス>            データ保存先フォルダ (省略時は OS 標準の DATA_DIR)
  --version <タグ>             インストールするバージョンタグ (例: v0.0.26 / 省略時は最新版)
  --repo <owner/repo>          GitHub リポジトリ (既定: kh813/otokuman)
  --bin-dir <パス>             otokuman-ctl シンボリックリンク配置先 (既定: /usr/local/bin)
  --no-symlink                 PATH 上のシンボリックリンクを作成しない
  --setup-rapidocr             デプロイ後に RapidOCR 環境も自動構築する
  --skip-ollama                --setup-rapidocr 時に Ollama モデル取得をスキップ
  --dry-run                    変更せず実行予定内容のみ表示
  -h, --help                   このヘルプを表示
EOF
}

log_info() { printf '[%s] [INFO] %s\n' "$(date '+%Y-%m-%dT%H:%M:%S%z')" "$1"; }
log_warn() { printf '[%s] [WARN] %s\n' "$(date '+%Y-%m-%dT%H:%M:%S%z')" "$1" >&2; }

download_with_progress() {
  local url="$1" out="$2" label="${3:-downloading}"
  if [ -t 2 ]; then
    printf '  -> %s\n' "$label" >&2
    curl -fL --progress-bar --connect-timeout 30 --speed-limit 1024 --speed-time 60 --retry 3 --retry-delay 5 -H "User-Agent: otokuman-installer" -o "$out" "$url"
  else
    curl -fsSL --connect-timeout 30 --speed-limit 1024 --speed-time 60 --retry 3 --retry-delay 5 -H "User-Agent: otokuman-installer" -o "$out" "$url"
  fi
}

while [ $# -gt 0 ]; do
  case "$1" in
    --dir|--install-dir)
      [ $# -ge 2 ] && [ -n "${2:-}" ] || { echo "エラー: $1 の後にパスを指定してください。" >&2; exit 2; }
      INSTALL_DIR="$2"
      shift 2
      ;;
    --data-dir)
      [ $# -ge 2 ] && [ -n "${2:-}" ] || { echo "エラー: --data-dir の後にパスを指定してください。" >&2; exit 2; }
      DATA_DIR="$2"
      shift 2
      ;;
    --version)
      [ $# -ge 2 ] && [ -n "${2:-}" ] || { echo "エラー: --version の後にタグを指定してください。" >&2; exit 2; }
      TARGET_VERSION="$2"
      shift 2
      ;;
    --repo)
      [ $# -ge 2 ] && [ -n "${2:-}" ] || { echo "エラー: --repo の後にリポジトリ名を指定してください。" >&2; exit 2; }
      REPO="$2"
      shift 2
      ;;
    --bin-dir)
      [ $# -ge 2 ] && [ -n "${2:-}" ] || { echo "エラー: --bin-dir の後にパスを指定してください。" >&2; exit 2; }
      BIN_DIR="$2"
      shift 2
      ;;
    --no-symlink)
      NO_SYMLINK=1
      shift
      ;;
    --setup-rapidocr)
      SETUP_RAPIDOCR=1
      shift
      ;;
    --skip-ollama)
      SKIP_OLLAMA=1
      shift
      ;;
    --dry-run)
      DRY_RUN=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "エラー: 不明なオプションです: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

resolve_asset_name() {
  local os_name arch_name
  os_name="$(uname -s)"
  arch_name="$(uname -m)"
  case "${os_name}:${arch_name}" in
    Darwin:arm64)            printf 'otokuman-mac-arm64.zip' ;;
    Linux:x86_64|Linux:amd64) printf 'otokuman-linux-x64.zip' ;;
    *)
      echo "エラー: 未対応の OS/アーキテクチャです: ${os_name}/${arch_name}" >&2
      echo "対応バイナリ: macOS arm64 / Linux x86_64" >&2
      exit 1
      ;;
  esac
}

sha256_file() {
  local target="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$target" | awk '{print tolower($1)}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$target" | awk '{print tolower($1)}'
  else
    echo "エラー: sha256sum または shasum が見つかりません。" >&2
    exit 1
  fi
}

extract_zip() {
  local zip_path="$1" dst_dir="$2"
  mkdir -p "$dst_dir"
  if command -v unzip >/dev/null 2>&1; then
    unzip -q -o "$zip_path" -d "$dst_dir"
  elif command -v python3 >/dev/null 2>&1; then
    python3 -m zipfile -e "$zip_path" "$dst_dir"
  else
    echo "エラー: unzip または python3 が見つかりません。" >&2
    exit 1
  fi
}

ensure_writable_dir() {
  local target="$1"
  if [ -d "$target" ]; then
    if [ -w "$target" ]; then
      return 0
    fi
  else
    if mkdir -p "$target" 2>/dev/null; then
      return 0
    fi
  fi
  if command -v sudo >/dev/null 2>&1; then
    log_info "$target の作成・所有権設定に sudo を使用します..."
    sudo mkdir -p "$target"
    sudo chown "$(id -un):$(id -gn)" "$target"
    return 0
  fi
  echo "エラー: $target を作成または書き込みできません。--dir ~/otokuman 等の書き込み可能なパスを指定してください。" >&2
  exit 1
}

ASSET_NAME="$(resolve_asset_name)"

if [ "$DRY_RUN" -eq 1 ]; then
  echo "DryRun: GitHub Releases ($REPO) から $ASSET_NAME を一時フォルダへ取得・SHA-256 検証・selftest 後、$INSTALL_DIR へ展開します。"
  if [ "$NO_SYMLINK" -eq 0 ]; then
    echo "DryRun: PATH 上のシンボリックリンク (${BIN_DIR:-/usr/local/bin}/otokuman-ctl -> $INSTALL_DIR/otokuman-ctl.sh) を作成します。"
  fi
  exit 0
fi

if ! command -v curl >/dev/null 2>&1; then
  echo "エラー: curl が見つかりません。" >&2
  exit 1
fi

if [ -n "$TARGET_VERSION" ]; then
  API_URL="https://api.github.com/repos/${REPO}/releases/tags/${TARGET_VERSION}"
else
  API_URL="https://api.github.com/repos/${REPO}/releases/latest"
fi

TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/otokuman-install.XXXXXX")"
trap 'rm -rf "$TMP_DIR"' EXIT

log_info "[1/5] リリース情報を取得しています ($REPO / $ASSET_NAME)..."
REL_JSON="$TMP_DIR/release.json"
curl -fsSL -H "Accept: application/vnd.github+json" -H "User-Agent: otokuman-installer" -o "$REL_JSON" "$API_URL"

parse_release_json() {
  local json_file="$1" want_asset="$2"
  if command -v python3 >/dev/null 2>&1; then
    python3 - "$json_file" "$want_asset" << 'PY'
import json, sys
with open(sys.argv[1], "r", encoding="utf-8") as f:
    rel = json.load(f)
tag = (rel.get("tag_name") or "").strip()
zip_url = ""
chk_url = ""
for a in rel.get("assets") or []:
    name = a.get("name") or ""
    url = a.get("browser_download_url") or ""
    if name == sys.argv[2]:
        zip_url = url
    elif name == "checksums.txt":
        chk_url = url
print(tag)
print(zip_url)
print(chk_url)
PY
  else
    local tag zip_url chk_url
    tag="$(grep -Eo '"tag_name"[[:space:]]*:[[:space:]]*"[^"]+"' "$json_file" | head -n1 | sed -E 's/.*"([^"]+)"$/\1/')"
    zip_url="$(grep -Eo '"browser_download_url"[[:space:]]*:[[:space:]]*"https://[^"]*/'"$want_asset"'"' "$json_file" | head -n1 | sed -E 's/.*"([^"]+)"$/\1/')"
    chk_url="$(grep -Eo '"browser_download_url"[[:space:]]*:[[:space:]]*"https://[^"]*/checksums\.txt"' "$json_file" | head -n1 | sed -E 's/.*"([^"]+)"$/\1/')"
    printf '%s\n%s\n%s\n' "$tag" "$zip_url" "$chk_url"
  fi
}

META="$(parse_release_json "$REL_JSON" "$ASSET_NAME")"
TAG="$(printf '%s\n' "$META" | sed -n '1p')"
ZIP_URL="$(printf '%s\n' "$META" | sed -n '2p')"
CHK_URL="$(printf '%s\n' "$META" | sed -n '3p')"

if [ -z "$TAG" ] || [ -z "$ZIP_URL" ] || [ -z "$CHK_URL" ]; then
  echo "エラー: リリース情報から $ASSET_NAME または checksums.txt の URL を取得できませんでした。" >&2
  exit 1
fi

for u in "$ZIP_URL" "$CHK_URL"; do
  case "$u" in
    https://github.com/*|https://*.githubusercontent.com/*) ;;
    *)
      echo "エラー: 許可されていないダウンロード元 URL を拒否しました: $u" >&2
      exit 1
      ;;
  esac
done

ZIP_PATH="$TMP_DIR/$ASSET_NAME"
CHK_PATH="$TMP_DIR/checksums.txt"

log_info "[2/5] $TAG を一時フォルダへダウンロードしています..."
download_with_progress "$CHK_URL" "$CHK_PATH" "checksums.txt"
download_with_progress "$ZIP_URL" "$ZIP_PATH" "$ASSET_NAME ($TAG)"

log_info "[3/5] SHA-256 検証および事前検証 (selftest) を実行しています..."
EXPECTED_HASH="$(awk -v f="$ASSET_NAME" '$2 == f {print tolower($1); exit}' "$CHK_PATH")"
if [ -z "$EXPECTED_HASH" ]; then
  echo "エラー: checksums.txt に $ASSET_NAME のハッシュがありません。" >&2
  exit 1
fi
ACTUAL_HASH="$(sha256_file "$ZIP_PATH")"
if [ "$ACTUAL_HASH" != "$EXPECTED_HASH" ]; then
  echo "エラー: SHA-256 チェックサムが一致しません (expected=$EXPECTED_HASH actual=$ACTUAL_HASH)" >&2
  exit 1
fi
log_info "SHA-256 検証 OK ($TAG)"

EXTRACT_DIR="$TMP_DIR/extracted"
extract_zip "$ZIP_PATH" "$EXTRACT_DIR"

if [ ! -f "$EXTRACT_DIR/otokuman" ] || [ ! -f "$EXTRACT_DIR/updater" ] || [ ! -f "$EXTRACT_DIR/otokuman-ctl.sh" ]; then
  echo "エラー: 展開した ZIP に必要なファイル (otokuman / updater / otokuman-ctl.sh) が揃っていません。" >&2
  exit 1
fi

chmod +x "$EXTRACT_DIR/otokuman" "$EXTRACT_DIR/updater" "$EXTRACT_DIR/otokuman-ctl.sh"

"$EXTRACT_DIR/otokuman" selftest

ensure_writable_dir "$INSTALL_DIR"

log_info "[4/5] $INSTALL_DIR へデプロイしています..."
for f in otokuman updater otokuman-ctl.sh config.yaml.example README.md; do
  if [ -f "$EXTRACT_DIR/$f" ]; then
    cp -f "$EXTRACT_DIR/$f" "$INSTALL_DIR/$f"
  fi
done
chmod +x "$INSTALL_DIR/otokuman" "$INSTALL_DIR/updater" "$INSTALL_DIR/otokuman-ctl.sh"

log_info "[5/5] CLI リンクと初期チェックを実行しています..."

LINK_PATH=""
if [ "$NO_SYMLINK" -eq 0 ]; then
  TARGET_BIN_DIR="${BIN_DIR:-/usr/local/bin}"
  if [ -d "$TARGET_BIN_DIR" ] && [ -w "$TARGET_BIN_DIR" ]; then
    ln -sfn "$INSTALL_DIR/otokuman-ctl.sh" "$TARGET_BIN_DIR/otokuman-ctl"
    LINK_PATH="$TARGET_BIN_DIR/otokuman-ctl"
  elif [ -z "$BIN_DIR" ] && command -v sudo >/dev/null 2>&1; then
    if sudo mkdir -p "$TARGET_BIN_DIR" && sudo ln -sfn "$INSTALL_DIR/otokuman-ctl.sh" "$TARGET_BIN_DIR/otokuman-ctl"; then
      LINK_PATH="$TARGET_BIN_DIR/otokuman-ctl"
    fi
  else
    FALLBACK_BIN="${BIN_DIR:-$HOME/.local/bin}"
    mkdir -p "$FALLBACK_BIN"
    ln -sfn "$INSTALL_DIR/otokuman-ctl.sh" "$FALLBACK_BIN/otokuman-ctl"
    LINK_PATH="$FALLBACK_BIN/otokuman-ctl"
  fi
fi

# Initialize default config/data layout via `otokuman check`
if [ -n "$DATA_DIR" ]; then
  OTOKUMAN_INSTALL_DIR="$INSTALL_DIR" OTOKUMAN_DATA_DIR="$DATA_DIR" "$INSTALL_DIR/otokuman" check || true
else
  OTOKUMAN_INSTALL_DIR="$INSTALL_DIR" "$INSTALL_DIR/otokuman" check || true
fi

if [ "$SETUP_RAPIDOCR" -eq 1 ]; then
  CTL_ARGS=(--setup-rapidocr --install-dir "$INSTALL_DIR")
  [ -n "$DATA_DIR" ] && CTL_ARGS+=(--data-dir "$DATA_DIR")
  [ "$SKIP_OLLAMA" -eq 1 ] && CTL_ARGS+=(--skip-ollama)
  "$INSTALL_DIR/otokuman-ctl.sh" "${CTL_ARGS[@]}"
fi

echo ""
echo "============================================================"
echo "otokuman ($TAG) のデプロイが完了しました！"
echo "  デプロイ先  : $INSTALL_DIR"
if [ -n "$LINK_PATH" ]; then
  echo "  CLI リンク  : $LINK_PATH -> $INSTALL_DIR/otokuman-ctl.sh"
fi
echo "  状態確認    : otokuman-ctl --status"
echo "  RapidOCR導入: otokuman-ctl --setup-rapidocr"
echo "  サーバ起動  : $INSTALL_DIR/otokuman serve"
echo "============================================================"
