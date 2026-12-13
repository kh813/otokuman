# AGENTS.md — otokuman 開発・整形ルール

このリポジトリ（Windows / macOS / Linux クロスプラットフォーム）を編集するすべてのエージェント・開発者が厳守すべきルールです。

## 1. 文字コード・BOM・改行コードのルール（最重要）

OS やシェルごとのパーサー挙動の違いにより、**ファイル種別ごとに以下を厳密に守ること**（[scripts/setup_ps1_test.go](scripts/setup_ps1_test.go) で自動検査されます）。

| ファイル種別 | 対象例 | エンコーディング | BOM | 改行コード | 理由 |
|---|---|---|---|---|---|
| **ディスク実行 `.ps1`** | `otokuman-ctl.ps1`, `scripts/setup.Tests.ps1`, `scripts/verify.ps1` | UTF-8 | **必須（1個のみ）** | **CRLF** | Windows PowerShell 5.1 は BOM なし `.ps1` を Shift-JIS / CP1252 で解釈し、日本語文字化けや構文エラーを起こすため。二重 BOM (`EF BB BF EF BB BF`) も厳禁。 |
| **`irm \| iex` 実行 `.ps1`** | `install.ps1` | **純 7-bit ASCII のみ** | **禁止** | **CRLF** | Windows PowerShell 5.1 の `irm \| iex` は UTF-8 BOM を先頭文字 `U+FEFF` として残すため、`[CmdletBinding()] param(...)` が `UnexpectedAttribute` エラーになる。一方 BOM なしで非 ASCII を含むと `-File` / `ParseFile` が失敗するため、**BOM なし＋純 ASCII** が唯一の全経路安全解。 |
| **macOS / Linux `.sh`** | `otokuman-ctl.sh`, `install.sh`, `scripts/setup_sh_test.sh` | UTF-8 | **禁止** | **LF** | CRLF や BOM があると shebang (`#!/usr/bin/env bash`) や `set -euo pipefail` が壊れるため。必ず `chmod +x` を付与する。 |
| **Windows `.cmd` / `.bat`** | 動的生成する `otokuman-ctl.cmd` 等 | ASCII | **禁止** | **CRLF** | `cmd.exe` は UTF-8 BOM をコマンド名の一部として誤認しエラーになるため。 |
| **Go / Web / YAML / MD** | `*.go`, `*.js`, `*.html`, `*.css`, `*.yaml`, `*.yml`, `*.json`, `*.md`, `Makefile` | UTF-8 | **禁止** | **LF** | 標準クロスプラットフォーム形式（`.gitattributes` 準拠）。 |

### PowerShell 5.1 互換性の追加ルール
- **PowerShell 7 専用構文は禁止**: `?.`（null 条件）、`??`（null 合体）、`?:`（三項演算子）などは Windows 標準の PowerShell 5.1 で構文エラーになる。
- **`iex` 経由スクリプト (`install.ps1`) にトップレベルの `[CmdletBinding()]` や `param(...)` を置かない**: Windows PowerShell 5.1 の `Invoke-Expression` (`iex`) はトップレベルの `[CmdletBinding()]` を `UnexpectedAttribute` で拒否するため、本体は `function Install-Otokuman { ... }` でラップして末尾で呼び出す。
- **`iex` 経由スクリプト (`install.ps1`) 内で `exit` を使わない**: ユーザーの PowerShell ウィンドウ自体が閉じてしまうため、`return` または `throw` を使う。
- **YAML 編集時のインデント保持**: Go (`yaml.v3`) が 4 スペース出力する場合があるため、設定ファイル編集スクリプトは対象セクションの既存インデント幅を自動検出して合わせる。

## 2. デプロイ・安全設計の不変ルール
- **単一デプロイ先 (`INSTALL_DIR`)**: 3 OS 共通で実行ファイル自身の配置フォルダを既定とする（Windows 既定 `C:\otokuman`、macOS / Linux 既定 `/opt/otokuman`）。別フォルダ（`C:\Program Files\otokuman` 等）へ複製しない。
- **データ分離 (`DATA_DIR`)**: DB・画像・`config.yaml`・バックアップは `INSTALL_DIR` と分離して保持する（Windows `C:\ProgramData\otokuman`、macOS `~/Library/Application Support/otokuman`、Linux `~/.local/share/otokuman`）。
- **Windows ACL**: `INSTALL_DIR` に `icacls` を適用する際は一般ユーザー読取実行 (`Users:(OI)(CI)RX`) を維持し、`/inheritance:r` で共有・一般アクセスを破壊しない。
- **共有依存の非破壊**: アンインストール時に Ollama・取得済みモデル・cloudflared・Cloudflare Tunnel 自体は絶対に削除しない。
- **更新時の同期**: CLI (`--upgrade`)・Web UI (`internal/updater`) いずれの更新経路でも、同じ `INSTALL_DIR` 内のバイナリと `otokuman-ctl` スクリプトを同期更新する。

## 3. 変更後の必須検証
変更をコミット・プッシュする前に以下を実行し、すべてパスすることを確認する：

1. `make verify`（`gofmt` / `go vet` / `staticcheck` / `go test -race ./...` / 3 OS クロスビルド / `selftest`）
2. `bash ./scripts/setup_sh_test.sh ./bin/otokuman`（`.sh` 構文・シンボリックリンク解決・RapidOCR E2E）
3. `go test -count=1 ./scripts/...`（`.ps1` の BOM / ASCII / PS 5.1 不変条件チェック）
4. 可能なら `pwsh` で全 `.ps1` の `Parser::ParseFile` および `install.ps1` の `Parser::ParseInput` 検証
5. GitHub Actions CI（`verify-ubuntu` および実機 `verify-windows`）の緑確認
