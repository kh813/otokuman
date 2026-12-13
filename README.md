# otokuman — 優待券・ポイント残高管理アプリ

株主優待券・各種クーポン・ポイントをスマートフォン（PWA）から撮影・登録・検索・残高管理するための個人向け Web アプリケーションです。

## 特長

- **完全ローカル OCR**: 外部の OCR / LLM API を使わず、完全ローカル環境（高速 Python `rapidocr-onnxruntime` + 軽量 Ollama テキスト分析、またはローカル Ollama VLM / OpenAI 互換サーバ）のみで動作します。券面画像や券番号は自宅サーバの外へ送信しません。
- **正確な残高管理**: 利用 (`use`)・取消 (`cancel`)・補正 (`adjust`) を符号付きトランザクション履歴で管理し、`initial_amount + SUM(delta) = remaining_amount` を常時検証します。
- **店頭提示画面**: 券番号・PIN の拡大表示に加え、QR / Code128 / EAN13 等のスキャン用バーコード画像を生成表示し、Wake Lock で画面点灯を維持します。
- **Webhook 期限通知**: Slack / Google Chat の Incoming Webhook に複数送信先対応で期限リマインドを配信します（送信先ごとの独立状態・自動再試行・テスト送信対応）。
- **安全なセルフアップデート**: 独立した `updater.exe` サービスが Ed25519 署名と SHA-256 を検証したうえで停止・置換・ヘルスチェック・自動ロールバックを行います。

---

## Windows 運用コマンド集（そのままコピペ可）

[GitHub Releases](https://github.com/kh813/otokuman/releases/latest) から `otokuman-win-x64.zip` をダウンロード・展開し、展開先フォルダ（`otokuman.exe` と `otokuman-ctl.ps1` が同じ直下にあります）で **管理者権限の PowerShell** を開いて実行してください（`--status` / `--version` / `--help` は一般権限でも実行できます）。

### 1. 初回セットアップ / 修復

新規導入・環境修復（既存データは保持・PC スペックに応じたおすすめ OCR モデルも自動導入）：

```powershell
.\otokuman-ctl.ps1
```

変更を行わず実行内容だけ事前確認したい場合：

```powershell
.\otokuman-ctl.ps1 -WhatIf
```

### 2. アップグレード

通常アップグレード（サービスを一時停止 → 最新版バイナリへ入替 → サービス再起動。既存データは保持）：

```powershell
.\otokuman-ctl.ps1 --upgrade
```

強制アップグレード＆復旧（バイナリ破損・欠損・サービス未起動/未登録/異常時でも強制的にバイナリを置き換え、サービスを再登録して起動）：

```powershell
.\otokuman-ctl.ps1 --force-upgrade
```

設定ファイル (`config.yaml`) も最新の初期テンプレートで上書きしつつ強制アップグレード：

```powershell
.\otokuman-ctl.ps1 --force-upgrade -ResetConfig
```

バージョンを指定して強制アップグレード：

```powershell
.\otokuman-ctl.ps1 --force-upgrade -TargetVersion v0.0.25
```

### 3. サービス管理（再起動・起動・停止・状態確認）

サービス再起動（ポート占有中の手動起動プロセスも整理して再起動）：

```powershell
.\otokuman-ctl.ps1 --restart
```

サービス起動：

```powershell
.\otokuman-ctl.ps1 --start
```

サービス停止（手動起動プロセスも含めて停止）：

```powershell
.\otokuman-ctl.ps1 --stop
```

サービス稼働状態・稼働バージョン・OCR 状態・アクセス URL の確認（一般権限で実行可）：

```powershell
.\otokuman-ctl.ps1 --status
```

`otokuman-ctl.ps1` と導入済み `otokuman.exe` のバージョン確認（一般権限で実行可）：

```powershell
.\otokuman-ctl.ps1 --version
```

オプション一覧（ヘルプ）表示（一般権限で実行可）：

```powershell
.\otokuman-ctl.ps1 --help
```

### 4. OCR（高速 Python RapidOCR + 軽量 Ollama テキスト分析）のセットアップ

**おすすめ・高速ハイブリッド構成**: 画像の文字起こしは Python `rapidocr-onnxruntime`（約 50MB・1〜2 秒、Go バイナリと同階層の `venv` にポータブル Python で自動構築）で行い、文字起こしテキストから社名・金額・ポイント・有効期限・利用条件を軽量 Ollama テキストモデル（`qwen2.5:3b` 等・テキストのみなので 1〜3 秒）で分類します：

```powershell
.\otokuman-ctl.ps1 --setup-rapidocr
```

Ollama を一切使わず RapidOCR + ルール解析だけで最速導入したい場合（約 50MB・数十秒で完了）：

```powershell
.\otokuman-ctl.ps1 --setup-rapidocr -SkipOllama
```

ハイブリッド分析用の軽量 Ollama モデルを指定して導入する場合（例: 超軽量 `qwen2.5:1.5b` 約 1.0GB）：

```powershell
.\otokuman-ctl.ps1 --setup-rapidocr -OcrModel qwen2.5:1.5b
```

Ollama の VLM モデル単体で画像読み取りを行う場合：

```powershell
.\otokuman-ctl.ps1 --setup-ocr
```

### 5. ヘルスチェック・手動バックアップ

設定・DB 整合性・OCR 疎通・権限の診断：

```powershell
& "C:\Program Files\otokuman\otokuman.exe" check
```

DB と画像セットの手動バックアップ実行：

```powershell
& "C:\Program Files\otokuman\otokuman.exe" backup
```

### 6. アンインストール

アプリ専用サービスと実行ファイルのみ解除（`C:\ProgramData\otokuman` のデータおよび共有の Ollama / cloudflared は保持）：

```powershell
.\otokuman-ctl.ps1 --uninstall
```

全データ（DB・画像・設定・バックアップ・ログ）も完全削除（安全パス検証と `DELETE` 確認プロンプトあり）：

```powershell
.\otokuman-ctl.ps1 --uninstall -PurgeData
```

---

## macOS / Linux 運用コマンド集

`otokuman-mac-arm64.zip` または `otokuman-linux-x64.zip` を展開したフォルダ（`otokuman` と `otokuman-ctl.sh` が同じ直下にあります）で実行してください：

RapidOCR 環境の構築（既存 Python 3 を優先活用し、未導入時はポータブル Python を自動取得して同階層の `venv` に構築）：

```bash
./otokuman-ctl.sh --setup-rapidocr
```

環境・導入状態の確認：

```bash
./otokuman-ctl.sh --status
```

バージョン確認：

```bash
./otokuman-ctl.sh --version
```

オプション一覧表示：

```bash
./otokuman-ctl.sh --help
```

---

## 通知の配送保証（at-least-once）について

外部 Webhook（Slack / Google Chat）とローカル SQLite の間には分散トランザクションが存在しないため、**配送保証は at-least-once** です。通常運用では `notification_log` の主キー `(voucher_id, destination_id, days_before, expires_at)` により二重送信を抑止しますが、Webhook 送信成功直後に DB 記録前にプロセスが異常終了した場合、再起動後に同一通知が重複送信される可能性があります。通知本文に券番号・PIN・画像は含めません。

## バックアップと復元手順

毎日 `backup.time`（既定 03:00 JST）に `VACUUM INTO` で一貫性のある DB スナップショットと参照画像セットを `C:\ProgramData\otokuman\backups\backup-YYYYMMDD-HHMMSS\` に作成し、SHA-256 ハッシュと残高整合性を自動検証します。稼働中の WAL ファイルを直接コピーしないでください。

1. サービスを停止します：

```powershell
.\otokuman-ctl.ps1 --stop
```

2. 退避のため現行の `C:\ProgramData\otokuman\app_data.db`（および `-wal` / `-shm`）と `C:\ProgramData\otokuman\uploads\images` を別フォルダへ退避します。
3. 復元するバックアップセット（例: `C:\ProgramData\otokuman\backups\backup-20261213-030000`）の `app_data.db` を `C:\ProgramData\otokuman\app_data.db` にコピーします（`-wal` / `-shm` は削除した状態にします）。
4. バックアップセット内の `images\*` を `C:\ProgramData\otokuman\uploads\images\` にコピーします。
5. 残高整合性を検査します：

```powershell
& "C:\Program Files\otokuman\otokuman.exe" check
```

6. サービスを起動します：

```powershell
.\otokuman-ctl.ps1 --start
```

## updater を使わない手動復旧手順

自動ロールバックでも復旧できない重大障害時は、まず強制アップグレードでの自動復旧をお試しください：

```powershell
.\otokuman-ctl.ps1 --force-upgrade
```

旧版へ手動ロールバックする場合は以下の手順で復旧します：

1. サービスを停止します：

```powershell
.\otokuman-ctl.ps1 --stop
```

2. `C:\ProgramData\otokuman\update\rollback\otokuman.exe.old`（または GitHub Releases から再取得・署名検証済みの旧版 `otokuman.exe`）を `C:\Program Files\otokuman\otokuman.exe` に配置します。
3. 必要に応じて上記の「バックアップからの復元手順」で更新前の DB・画像を復元します。
4. `C:\ProgramData\otokuman\update_state.json` の `"maintenance": false` を確認（またはファイルを削除）します。
5. 正常性を確認し、サービスを起動します：

```powershell
& "C:\Program Files\otokuman\otokuman.exe" check
.\otokuman-ctl.ps1 --start
```

---

## 開発・ローカル検証（macOS）

全検証（`gofmt` / `go vet` / `staticcheck` / 全テスト `-race` / 3OS クロスビルド / `selftest`）：

```bash
make verify
```

ローカル開発起動（既定は `auth.mode: none` / `0.0.0.0:8080` でローカル・LAN IP からそのままアクセス可能）：

```bash
export OTOKUMAN_DATA_DIR=./data
./bin/otokuman serve
```
