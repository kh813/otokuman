# otokuman — 優待券・ポイント残高管理アプリ

株主優待券・各種クーポン・ポイントをスマートフォン（PWA）から撮影・登録・検索・残高管理するための個人向け Web アプリケーションです。

## 特長

- **完全ローカル OCR**: Python や外部 OCR/LLM API を使わず、Go シングルバイナリ (`CGO_ENABLED=0`) とローカル Ollama（またはローカル OpenAI 互換サーバ）のみで動作します。券面画像や券番号は自宅サーバの外へ送信しません。
- **正確な残高管理**: 利用 (`use`)・取消 (`cancel`)・補正 (`adjust`) を符号付きトランザクション履歴で管理し、`initial_amount + SUM(delta) = remaining_amount` を常時検証します。
- **店頭提示画面**: 券番号・PIN の拡大表示に加え、QR / Code128 / EAN13 等のスキャン用バーコード画像を生成表示し、Wake Lock で画面点灯を維持します。
- **Webhook 期限通知**: Slack / Google Chat の Incoming Webhook に複数送信先対応で期限リマインドを配信します（送信先ごとの独立状態・自動再試行・テスト送信対応）。
- **安全なセルフアップデート**: 独立した `updater.exe` サービスが Ed25519 署名と SHA-256 を検証したうえで停止・置換・ヘルスチェック・自動ロールバックを行います。

## 開発・ローカル検証（macOS）

```bash
# 全検証（gofmt / go vet / staticcheck / 全テスト -race / 3OSクロスビルド / selftest）
make verify

# ローカル開発起動（既定は auth.mode: none / 0.0.0.0:8080 でローカル・LAN IP からそのままアクセス可能）
export OTOKUMAN_DATA_DIR=./data
./bin/otokuman serve
# 外部公開する場合は config.yaml で server.listen: "127.0.0.1:8080" および auth.mode: cf_access を有効化してください
```

## Windows Native 本番セットアップ

GitHub Releases から `otokuman-win-x64.zip` をダウンロードして展開し、展開先フォルダで管理者権限の PowerShell から実行します（何度実行しても安全な冪等構成です）。

```powershell
# 新規導入 / 修復（ハードウェアスペックに応じた推奨 OCR モデルの自動取得・設定も実行）
.\scripts\setup.ps1

# ハードウェアスペックを診断して推奨 OCR モデルを自動セットアップ（単独実行可）
.\scripts\setup.ps1 -SetupOcr
# モデルを手動指定する場合: .\scripts\setup.ps1 -SetupOcr -OcrModel qwen2.5vl:3b

# 通常アップグレード（サービスを一時停止してバイナリを入替・再起動。データは保持）
.\scripts\setup.ps1 --upgrade

# 強制アップグレード＆復旧（バイナリ破損・サービス未起動/未登録/異常時でも強制置換・再登録して起動）
.\scripts\setup.ps1 --force-upgrade
# OCR セットアップも同時に行う場合: .\scripts\setup.ps1 --force-upgrade -SetupOcr

# サービスの再起動 / 起動 / 停止 / 稼働状態・バージョン確認（ハイフンなしでも実行可能）
.\scripts\setup.ps1 -Restart   # または .\scripts\setup.ps1 restart
.\scripts\setup.ps1 -Start
.\scripts\setup.ps1 -Stop
.\scripts\setup.ps1 -Status    # 状態確認のみ（一般権限でも実行可能）
.\scripts\setup.ps1 -Version   # setup.ps1 と導入済みバイナリのバージョン確認（一般権限可）

# 変更内容の事前確認
.\scripts\setup.ps1 -WhatIf

# アンインストール（アプリ専用サービス・実行ファイルのみ解除。データと Ollama/cloudflared は保持）
.\scripts\setup.ps1 -Uninstall

# アンインストール＋データ完全削除（パス安全検証と確認プロンプトあり）
.\scripts\setup.ps1 -Uninstall -PurgeData
```

## 通知の配送保証（at-least-once）について

外部 Webhook（Slack / Google Chat）とローカル SQLite の間には分散トランザクションが存在しないため、**配送保証は at-least-once** です。通常運用では `notification_log` の主キー `(voucher_id, destination_id, days_before, expires_at)` により二重送信を抑止しますが、Webhook 送信成功直後に DB 記録前にプロセスが異常終了した場合、再起動後に同一通知が重複送信される可能性があります。通知本文に券番号・PIN・画像は含めません。

## バックアップと復元手順

毎日 `backup.time`（既定 03:00 JST）に `VACUUM INTO` で一貫性のある DB スナップショットと参照画像セットを `DATA_DIR/backups/backup-YYYYMMDD-HHMMSS/` に作成し、SHA-256 ハッシュと残高整合性を自動検証します。稼働中の WAL ファイルを直接コピーしないでください。

### 手動バックアップ

```powershell
otokuman.exe backup
```

### バックアップからの復元手順

1. サービスを停止します: `Stop-Service otokuman`
2. 退避のため現行の `DATA_DIR\app_data.db`（および `-wal` / `-shm`）と `DATA_DIR\uploads\images` を別フォルダへ退避します。
3. 復元するバックアップセット（例: `DATA_DIR\backups\backup-20261213-030000`）の `app_data.db` を `DATA_DIR\app_data.db` にコピーします（`-wal` / `-shm` は削除した状態にします）。
4. バックアップセット内の `images\*` を `DATA_DIR\uploads\images\` にコピーします。
5. `otokuman.exe check` を実行し、全券の残高整合性が `OK` であることを確認します。
6. サービスを起動します: `Start-Service otokuman`

## updater を使わない手動復旧手順

自動ロールバックでも復旧できない重大障害時は、以下の手順で手動復旧してください。

1. `Stop-Service otokuman-updater` および `Stop-Service otokuman` を実行します。
2. `DATA_DIR\update\rollback\otokuman.exe.old`（または GitHub Releases から再取得・署名検証済みの旧版 `otokuman.exe`）を `INSTALL_DIR\otokuman.exe` に配置します。
3. 必要に応じて上記の「バックアップからの復元手順」で更新前の DB・画像を復元します。
4. `DATA_DIR\update_state.json` の `"maintenance": false` を確認（またはファイルを削除）します。
5. `otokuman.exe check` を実行して正常性を確認し、`Start-Service otokuman`・`Start-Service otokuman-updater` で復帰します。
