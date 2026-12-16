# otokuman — 優待券・ポイント残高管理アプリ

株主優待券・各種クーポン・ポイントをスマートフォン（PWA）から撮影・登録・検索・残高管理するための個人向け Web アプリケーションです。

## 特長

- **完全ローカル OCR（日本語専用）**: 外部の OCR / LLM API を使わず、完全ローカル環境（高速 Python `rapidocr` 日本語専用モデル `japan_PP-OCRv4_rec_mobile` + 軽量 Ollama テキスト分析、またはローカル Ollama VLM / OpenAI 互換サーバ）のみで動作します。日本語の常用漢字・新字体を優先し、中国語簡体字への誤認識を防ぎます。券面画像や券番号は自宅サーバの外へ送信しません。
- **正確な残高管理**: 利用 (`use`)・取消 (`cancel`)・補正 (`adjust`) を符号付きトランザクション履歴で管理し、`initial_amount + SUM(delta) = remaining_amount` を常時検証します。
- **店頭提示画面**: 券番号・PIN の拡大表示に加え、QR / Code128 / EAN13 等のスキャン用バーコード画像を生成表示し、Wake Lock で画面点灯を維持します。
- **Webhook 期限通知**: Slack / Google Chat の Incoming Webhook に複数送信先対応で期限リマインドを配信します（送信先ごとの独立状態・自動再試行・テスト送信対応）。
- **安全なセルフアップデート**: 独立した `updater.exe` サービスが Ed25519 署名と SHA-256 を検証したうえで停止・置換・ヘルスチェック・自動ロールバックを行います。

---

## Windows 導入・運用コマンド集（そのままコピペ可）

### 1. 初回導入（ワンライナー・`Downloads` にゴミを残さず `C:\Program Files\otokuman` へ直接デプロイ）

**管理者権限の PowerShell** で実行します（一時フォルダで SHA-256 検証・`selftest` 通過後に `C:\Program Files\otokuman` の 1 箇所だけへ展開し、システム `PATH` に `otokuman-ctl` を登録して一時ファイルを自動削除します。DB・設定・画像は `C:\ProgramData\otokuman` に分離保持されます）：

```powershell
irm https://raw.githubusercontent.com/kh813/otokuman/main/install.ps1 | iex
```

配置先フォルダを最初から指定して導入したい場合（例: `C:\Shared\otokuman`）：

```powershell
$env:OTOKUMAN_DEPLOY_DIR = "C:\Shared\otokuman"; irm https://raw.githubusercontent.com/kh813/otokuman/main/install.ps1 | iex
```

導入完了後は、**新しい PowerShell ウィンドウであればどのフォルダからでも** `otokuman-ctl` コマンドをそのまま実行できます（`--status` / `--version` / `--help` は一般権限でも実行可。デプロイ先フォルダ内で `.\otokuman-ctl.ps1` を直接実行することもできます）。

環境修復（既存データは保持・サービス再確認）：

```powershell
otokuman-ctl
```

変更を行わず実行内容だけ事前確認したい場合：

```powershell
otokuman-ctl -WhatIf
```

### 2. アップグレード

通常アップグレード（サービスを一時停止 → デプロイ先をそのまま最新版へインプレース入替 → サービス再起動。既存データは保持）：

```powershell
otokuman-ctl --upgrade
```

強制アップグレード＆復旧（バイナリ破損・欠損・サービス未起動/未登録/異常時でも強制的にバイナリを置き換え、サービスを再登録して起動）：

```powershell
otokuman-ctl --force-upgrade
```

設定ファイル (`config.yaml`) も最新の初期テンプレートで上書きしつつ強制アップグレード：

```powershell
otokuman-ctl --force-upgrade -ResetConfig
```

バージョンを指定して強制アップグレード：

```powershell
otokuman-ctl --force-upgrade -TargetVersion v0.1.0
```

### 3. サービス管理（再起動・起動・停止・状態確認）

サービス再起動（ポート占有中の手動起動プロセスも整理して再起動）：

```powershell
otokuman-ctl --restart
```

サービス起動：

```powershell
otokuman-ctl --start
```

サービス停止（手動起動プロセスも含めて停止）：

```powershell
otokuman-ctl --stop
```

サービス稼働状態・稼働バージョン・OCR 状態・アクセス URL の確認（一般権限で実行可）：

```powershell
otokuman-ctl --status
```

設定ファイル (`config.yaml`) の構文・整合性を検証し、問題なければサービスを再起動して反映：

```powershell
otokuman-ctl --reload-config
```

`otokuman-ctl.ps1` と導入済み `otokuman.exe` のバージョン確認（一般権限で実行可）：

```powershell
otokuman-ctl --version
```

オプション一覧（ヘルプ）表示（一般権限で実行可）：

```powershell
otokuman-ctl --help
```

### 4. OCR（高速 Python RapidOCR + 軽量 Ollama テキスト分析）のセットアップ

**おすすめ・高速ハイブリッド構成**: 画像の文字起こしは Python `rapidocr` + `onnxruntime` の**日本語専用認識モデル**（`japan_PP-OCRv4_rec_mobile.onnx`・1〜2 秒、Go バイナリと同階層の `venv` にポータブル Python で自動構築）で行い、文字起こしテキストから社名・金額・ポイント・有効期限・利用条件を軽量 Ollama テキストモデル（`qwen2.5:3b` 等・テキストのみなので 1〜3 秒）で分類します：

```powershell
otokuman-ctl --setup-rapidocr
```

Ollama を一切使わず RapidOCR + ルール解析だけで最速導入したい場合（約 50MB・数十秒で完了）：

```powershell
otokuman-ctl --setup-rapidocr -SkipOllama
```

ハイブリッド分析用の軽量 Ollama モデルを指定して導入する場合（例: 超軽量 `qwen2.5:1.5b` 約 1.0GB）：

```powershell
otokuman-ctl --setup-rapidocr -OcrModel qwen2.5:1.5b
```

Ollama の VLM モデル単体で画像読み取りを行う場合：

```powershell
otokuman-ctl --setup-ocr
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

アプリ専用サービス・タスク・FW 規則・PATH 登録を解除（`C:\ProgramData\otokuman` のデータ、デプロイ先フォルダ、共有の Ollama / cloudflared は保持）：

```powershell
otokuman-ctl --uninstall
```

全データ（DB・画像・設定・バックアップ・ログ）も完全削除（安全パス検証と `DELETE` 確認プロンプトあり）：

```powershell
otokuman-ctl --uninstall -PurgeData
```

---

## macOS / Linux 導入・運用コマンド集

ワンライナー導入（`/tmp` で SHA-256 検証・`selftest` 後に `/opt/otokuman` へ直接展開し、`/usr/local/bin/otokuman-ctl` シンボリックリンクを作成）：

```bash
curl -fsSL https://raw.githubusercontent.com/kh813/otokuman/main/install.sh | bash
```

配置先を変更したい場合（`sudo` 不要でホーム配下へ置く例）：

```bash
curl -fsSL https://raw.githubusercontent.com/kh813/otokuman/main/install.sh | bash -s -- --dir ~/otokuman
```

RapidOCR 環境の構築（既存 Python 3 を優先活用し、未導入時はポータブル Python を自動取得して同階層の `venv` に構築）：

```bash
otokuman-ctl --setup-rapidocr
```

環境・導入状態の確認：

```bash
otokuman-ctl --status
```

バージョン確認：

```bash
otokuman-ctl --version
```

オプション一覧表示：

```bash
otokuman-ctl --help
```

---

## 通知の配送保証（at-least-once）について

外部 Webhook（Slack / Google Chat）とローカル SQLite の間には分散トランザクションが存在しないため、**配送保証は at-least-once** です。通常運用では `notification_log` の主キー `(voucher_id, destination_id, days_before, expires_at)` により二重送信を抑止しますが、Webhook 送信成功直後に DB 記録前にプロセスが異常終了した場合、再起動後に同一通知が重複送信される可能性があります。通知本文に券番号・PIN・画像は含めません。

## バックアップと復元手順

毎日 `backup.time`（既定 03:00 JST）に `VACUUM INTO` で一貫性のある DB スナップショットと参照画像セットを `C:\ProgramData\otokuman\backups\backup-YYYYMMDD-HHMMSS\` に作成し、SHA-256 ハッシュと残高整合性を自動検証します。稼働中の WAL ファイルを直接コピーしないでください。

1. サービスを停止します：

```powershell
otokuman-ctl --stop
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
otokuman-ctl --start
```

## updater を使わない手動復旧手順

自動ロールバックでも復旧できない重大障害時は、まず強制アップグレードでの自動復旧をお試しください：

```powershell
otokuman-ctl --force-upgrade
```

旧版へ手動ロールバックする場合は以下の手順で復旧します：

1. サービスを停止します：

```powershell
otokuman-ctl --stop
```

2. `C:\ProgramData\otokuman\update\rollback\otokuman.exe.old`（または GitHub Releases から再取得・署名検証済みの旧版 `otokuman.exe`）を `C:\Program Files\otokuman\otokuman.exe` に配置します。
3. 必要に応じて上記の「バックアップからの復元手順」で更新前の DB・画像を復元します。
4. `C:\ProgramData\otokuman\update_state.json` の `"maintenance": false` を確認（またはファイルを削除）します。
5. 正常性を確認し、サービスを起動します：

```powershell
& "C:\Program Files\otokuman\otokuman.exe" check
otokuman-ctl --start
```

---

## セキュリティ機能（SSL/HTTPS・パスワードロック）

Web 管理画面の **「設定 → セキュリティ設定（SSL / パスワードロック）」** から GUI で簡単に設定できます。

### SSL / HTTPS（自己署名証明書の自動生成＋任意証明書への差し替え）
- 設定画面で **「SSL (HTTPS) を有効にする」** をオンにして保存し、サービスを再起動（タスクトレイの「サービスを再起動」または `otokuman-ctl --restart`）すると HTTPS で待ち受けます。
- 証明書パスを空欄のまま有効にすると、`C:\ProgramData\otokuman\certs\selfsigned.crt` / `selfsigned.key`（ECDSA P-256、10 年有効、`localhost`・ホスト名・`127.0.0.1`・LAN IP を SAN に含む自己署名証明書）を自動生成して利用します。
- 任意の SSL 証明書に差し替えたい場合は、設定画面（または `config.yaml` の `server.tls.cert_file` / `server.tls.key_file`）に証明書と秘密鍵のパスを指定して再起動してください。
- `updater.exe`・`otokuman-tray.exe`・`otokuman-ctl.ps1` のローカルヘルスチェックは自動的に HTTPS（自己署名証明書含む）へ対応します。

### パスワードロック（アプリ組み込み Basic 認証）
- 設定画面からユーザー名（既定 `otokuman`）とパスワード（6文字以上）を保存すると、**再起動不要で即座に HTTP Basic 認証が有効**になり、ブラウザアクセス時にログインダイアログが表示されます。
- パスワードは PBKDF2-HMAC-SHA256（ランダムソルト）でハッシュ化して DB（`app_data.db`）に保存され、同一 IP から 5 回連続失敗すると 30 秒間一時ロックされます。
- パスワードを忘れた場合は、管理者 PowerShell から以下で復旧・解除できます：

```powershell
# パスワードロックを強制解除
& "C:\Program Files\otokuman\otokuman.exe" passwd --disable

# パスワードを再設定
& "C:\Program Files\otokuman\otokuman.exe" passwd --user otokuman --password "新しいパスワード"
```

---

## Windows タスクトレイ常駐アプリ (`otokuman-tray.exe`)

Windows 版の配布 ZIP には、通知領域（タスクトレイ）に常駐する軽量管理アプリ **`otokuman-tray.exe`** が同梱されています。導入時に Windows ログオン時の自動起動（`HKLM\...\Run`）へ自動登録され、アンインストール時（`otokuman-ctl --uninstall`）に自動解除されます（登録・起動を行わない場合は `-NoTray` を指定します）。

トレイアイコンは稼働状態に応じて色分けされます（**緑**: 稼働中 / **橙**: 一部機能低下 / **赤**: 停止中）。アイコンをクリック／右クリックすると以下の操作メニューが開きます：

- **Web UI をブラウザで開く**: ローカルの Web 画面を既定ブラウザで開きます（一般権限）
- **設定ファイルを開く (`config.yaml`)**: `.yaml` に関連付けられたエディタ（未関連付けなら `notepad.exe`）を UAC 昇格で開きます
- **設定を検証して再読み込み (UAC)**: `otokuman-ctl --reload-config` を実行し、`otokuman.exe check` で構文検証に通過した場合のみサービスを再起動して反映します（構文エラー時は稼働中サービスを壊しません）
- **サービス操作**（サブメニュー）: 再起動 / 起動 / 停止（UAC 昇格）および稼働ステータス表示（一般権限）
- **メンテナンス**（サブメニュー）: ヘルスチェック (`otokuman check`)、最新版アップグレード (UAC)、RapidOCR セットアップ (UAC)、データフォルダ (`C:\ProgramData\otokuman`)・ログフォルダを開く
- **タスクトレイを終了**: トレイアイコンのみを閉じます（`otokuman` Windows サービス本体は稼働を継続します）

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
