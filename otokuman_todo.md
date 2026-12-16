# otokuman 実装 ToDo リスト

仕様書: `otokuman_v0.5.md`（優待券・ポイント残高管理アプリ）
方針:
- 開発環境は macOS (`darwin/arm64`)、運用先は Windows Native (`windows/amd64`)、`CGO_ENABLED=0` の純 Go シングルバイナリ構成。
- 各フェーズの実装完了後、そのフェーズのテストコードを追加し、全テスト（および既存フェーズの回帰テスト）がパスするまで修正してから次フェーズへ進む。
- 各フェーズ完了時に本ファイルのチェックボックスを更新する。

---

## Phase 1: プロジェクト基盤・設定・ログ・時刻・パス解決・CLI スケルトン

### 実装項目
- [x] Go モジュール初期化 (`go.mod`)、ディレクトリ構成、`.gitignore` 作成
- [x] JST 固定 (`time/tzdata` 組み込み) とテスト差し替え可能な `Clock` インターフェース (`internal/clock`)
- [x] `INSTALL_DIR` / `DATA_DIR` パス解決と起動時ディレクトリ自動作成（カレントディレクトリ非依存・環境変数上書き対応）(`internal/paths`)
- [x] `config.yaml` スキーマ・既定値生成（既存ファイル非破壊）・厳格バリデーション (`internal/config`)
  - `auth.mode: none` は `127.0.0.1` かつ明示開発フラグ時のみ許可
  - `ocr.base_url` はループバック (`127.0.0.1` / `localhost` / `::1`) のみ許可
  - Webhook 送信先設定検証（URL 本体は設定に保存せず環境変数名のみ）
- [x] JSON Lines 日次ローテーションログ（30日保持、秘密情報マスク: Webhook URL・JWT・券番号・PIN・raw_text を出力禁止）(`internal/logging`)
- [x] CLI エントリポイント (`cmd/otokuman`: `serve`, `version`, `check`, `backup`, `install`, `uninstall`, `update`/`upgrade`, `selftest`) と `cmd/updater` スケルトン

### テスト・完了条件
- [x] `internal/clock`: JST 時刻変換・日付文字列生成・MockClock テスト
- [x] `internal/paths`: 環境変数指定・デフォルト解決・ディレクトリ初期化テスト
- [x] `internal/config`: 既定 `config.yaml` 生成・既存非破壊・不正設定拒否（非ループバック OCR、公開時 `auth.mode: none` 等）テスト
- [x] `internal/logging`: JSONL 出力・日次ファイル分割・30日超過ファイル削除・秘密情報マスクテスト
- [x] `go test ./...` 全パス

---

## Phase 2: SQLite DB・マイグレーション・ドメインモデル・CRUD・残高整合性

### 実装項目
- [x] 純 Go SQLite (`modernc.org/sqlite`) 接続層 (`internal/db`)
  - 接続ごとの `PRAGMA foreign_keys = ON`、`journal_mode=WAL`、`busy_timeout=5000`、`synchronous=NORMAL`
  - 書き込み接続の直列化
  - `PRAGMA user_version` + 埋め込み SQL マイグレーション（適用前の自動バックアップ対応）
- [x] 全テーブル・インデックス作成 (`categories` 初期6件、`vouchers`、`voucher_images`、`usage_logs`、`notification_log`)
- [x] ステータス導出（削除済み → 利用終了[manually_used/abandoned] → 利用開始前 → 期限切れ → 一部利用中 → 利用可能）および期限近接バッジ判定 (`internal/domain`)
- [x] リポジトリ層 (`internal/repo`)
  - 券 CRUD（登録・取得・更新・論理削除）、絞り込み（status/category/expiring_within）、キーワード検索 (`LIKE`)、並び替え（期限・登録日・残高・発行元）
  - 利用 (`use`: 残高超過拒否・int64 オーバーフロー検証)、取消 (`cancel`: 同額1回のみ)、補正 (`adjust`: メモ必須・残高負禁止)
  - 手動終了 (`close`: `manually_used`/`abandoned`) と解除 (`reopen`)
  - 利用履歴一覧（券別・全体時系列）
  - カテゴリ取得・追加・更新・削除
  - 全券残高検算 (`VerifyIntegrity`: `initial_amount + SUM(usage_logs.delta) == remaining_amount`)

### テスト・完了条件
- [x] 空 DB → 最新、および旧版 → 最新マイグレーション・既存データ保護・マイグレーション前バックアップテスト
- [x] 外部キー・CHECK 制約・取消の一意制約テスト
- [x] 10000pt の 3000/5000/2000 分割利用、残高超過拒否、取消・二重取消拒否、補正、close/reopen、論理削除テスト
- [x] ステータス導出の全分岐（境界日含む）と期限バッジテスト
- [x] 絞り込み・検索・並び替え・同時書き込み（WAL・busy_timeout）・残高検算テスト
- [x] `go test -race ./...` 全パス

---

## Phase 3: セキュリティ・Cloudflare Access JWT 認証・CSRF・REST API

### 実装項目
- [x] Cloudflare Access JWT (`Cf-Access-Jwt-Assertion`) 検証 (`internal/auth`)
  - JWKS 取得・キャッシュ・未知 `kid` 時のみ再取得
  - 許可アルゴリズム検証（RS256/ES256 等、`none` 拒否）、`kid`, `aud`, `iss`, `exp`, `nbf`, `email`/`email_verified` 検証
  - 不正時は 401 返却（JWT をログ出力しない）
- [x] CSRF / Origin 検証ミドルウェア（状態変更リクエストで `Origin` 完全一致 + カスタムヘッダ/CSRF トークン検証、CORS 原則無効）
- [x] セキュリティヘッダ付与（CSP, `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, `Referrer-Policy`）
- [x] メンテナンスモード制御（更新中は書き込み系 API を 503 返却）
- [x] ヘルスチェック (`GET /healthz`: liveness、Ollama 非依存 / `GET /readyz`: readiness、DB・Ollama 状態)
- [x] 券・利用・カテゴリ REST API (`internal/api`) と日本語エラーメッセージ

### テスト・完了条件
- [x] JWT 検証テスト（正常・署名改ざん・alg=none・iss/aud 不一致・期限切れ・nbf 未来・未許可メール・未知 kid 再取得）
- [x] 開発用 `auth.mode: none` 起動ガードテスト
- [x] Origin 不一致・CSRF ヘッダ欠落の拒否テスト、メンテナンス 503 テスト
- [x] 全 API エンドポイントの `httptest` 結合テスト（認証あり/なし、境界値、日本語エラー確認）
- [x] `/healthz`（Ollama 停止時でも 200）と `/readyz`（Ollama 状態反映）テスト
- [x] `go test -race ./...` 全パス

---

## Phase 4: 画像アップロード・前処理・バーコード解析・OCR 連携

### 実装項目
- [x] 画像保存・前処理 (`internal/media`)
  - サイズ上限 10MB、画素数上限（画像爆弾対策）、マジックバイト実データ形式判定（JPEG/PNG/WebP のみ、HEIC は拒否し案内）
  - EXIF 向き補正、長辺 `max_image_px` リサイズ、JPEG 再エンコードによる EXIF 完全除去
  - UUID ファイル名、`uploads/tmp/` 保存、SHA-256 重複検知（警告返却・拒否しない）、券確定時 `uploads/images/` 移動、24h 超過 `tmp` 自動削除
  - 認証付き画像配信 `GET /api/images/{id}` (`Cache-Control: private, no-store`、`uploads/` 静的配信なし)
- [x] 純 Go バーコード／QR 解析 (`gozxing`) (`internal/ocr/barcode.go`) — 検出値は VLM より優先し「バーコード読取」表示
- [x] `OCRProvider` インターフェース (`internal/ocr`)
  - `ollama` プロバイダ (`POST /api/chat`, `format` JSON スキーマ, `keep_alive: "5m"`, `temperature: 0`, `stream: false`)
  - `openai_compat` プロバイダ（ループバック限定）
  - 非ループバック `base_url` 送信拒否
- [x] Go 側正規化・検証ルール (`internal/ocr/normalize.go`)
  - 和暦（令和/平成/昭和/R/H/S）→西暦、多様な日本語日付表記→`YYYY-MM-DD`
  - 額面・ポイント・枚数抽出（全角・カンマ・単位対応）
  - 要確認フラグ（日付/金額解釈不能、金額<=0、VLM 読取の券番号/PIN は常に要確認）、過去日警告、未知カテゴリ空文字化、破損 JSON 1回再試行、失敗時手動入力フォールバック
  - `raw_text` はログ出力禁止＆既定で非永続化
- [x] 非同期 OCR ジョブキュー (`POST /api/uploads/{id}/ocr`, `GET /api/ocr/{job_id}`): 同時実行1件、1分あたりレート制限、タイムアウト制御

### テスト・完了条件
- [x] 画像アップロードテスト（サイズ超過・画像爆弾・拡張子偽装・HEIC 拒否・EXIF 除去確認・リサイズ・重複検知・確定移動・tmp 期限削除・未認証取得 401）
- [x] 合成 QR/Code128 画像によるバーコード読取テスト
- [x] 日付（和暦含む）・金額正規化・検証ルールの網羅的ユニットテスト
- [x] Ollama / OpenAI 互換モックテスト（正常・破損 JSON リトライ成功/失敗・タイムアウト・モデル未導入・非ループバック拒否・バーコード優先）
- [x] 同時実行1件・レート制限・API 結合テスト
- [x] `go test -race ./...` 全パス

---

## Phase 5: Webhook 通知・スケジューラ・バックアップ・復元・`check` コマンド

### 実装項目
- [x] Webhook 送信・送信先管理 (`internal/notify`)
  - Google Chat (`chat.googleapis.com`) / Slack (`hooks.slack.com`) のみ許可、HTTPS/443/userinfo なし、リダイレクト追従禁止、2xx のみ成功、タイムアウト・応答長制限・秘密情報マスク
  - 環境変数からのみ URL 読込、設定画面用マスク表示 API (`GET /api/notify/destinations`)
  - 送信先ごとの独立送信（並行数上限、片方失敗が他方に影響しない）
  - 日本語通知本文生成（同日まとめ1通、券番号・PIN・画像は絶対に含めない）
  - 個別テスト送信 (`POST /api/notify/test`、`notification_log` 非記録) & 失敗通知手動再送 (`POST /api/notify/retry`)
- [x] 通知スケジューラ (`internal/notify/scheduler.go`)
  - 毎日 `notify.time` (09:00 JST) 実行 + 起動時取りこぼし補完
  - 複数閾値跨ぎ時は最小閾値のみ通知、大きい閾値は `skipped`
  - 失敗時自動再試行（1分・5分・30分、最大3回）→ 上限後 `failed`
  - 期限変更時は新期限で再通知
- [x] バックアップ・検証・復元 (`internal/backup`)
  - 毎日 `backup.time` (03:00 JST) 自動実行 + `backup` CLI コマンド
  - SQLite `VACUUM INTO` による一貫性スナップショット + 対応画像バックアップセット + 欠落/SHA-256 整合性検証
  - 直近 `keep` (14) 世代保持、`copy_to` 複製、別フォルダ復元機能
- [x] `check` サブコマンド実装（設定・DB 残高検算・Ollama 疎通＆モデル存在・ディレクトリ権限）

### テスト・完了条件
- [x] Webhook URL 検証・リダイレクト拒否・マスク処理・通知本文に券番号/PIN 非含有テスト
- [x] Google Chat / Slack モックテスト（成功・4xx・5xx・片方のみ失敗・並行送信）
- [x] 時刻注入によるスケジューラテスト（30/7/3/1/0 日前対象判定、同日まとめ、二重送信抑制、複数閾値跨ぎ `skipped`、自動再試行→`failed`、期限変更再通知、テスト送信非記録、手動再送）
- [x] バックアップ作成・整合性検証・世代ローテーション・`copy_to` 複製・別フォルダへの復元＋データ一致検証テスト
- [x] `check` サブコマンドテスト
- [x] `go test -race ./...` 全パス

---

## Phase 6: レスポンシブ Web UI（日本語のみ）・PWA・店頭提示画面

### 実装項目
- [x] `web/` 静的ファイル構築と `go:embed` 組み込み（`server.static_dir` 外部優先対応）
- [x] モバイルファースト日本語 SPA UI
  - 一覧画面: 期限バッジ、ステータス/ジャンル/期限近接フィルタ、キーワード検索、4種並び替え、Ollama 停止バナー、通知失敗警告バナー、更新ありバッジ
  - 登録・編集画面: 撮影/選択、クライアント側 JPEG 変換＆1600px リサイズ、複数画像添付、重複警告、非同期 OCR 進捗、**元画像並列の確認画面**（要確認フラグ・バーコード読取バッジ・過去日警告）、写真なし手動登録
  - 詳細画面: 残高・ステータス・画像表示・利用履歴、枚数券ワンタップ「1枚使う」、利用登録（一部/全額・日付・メモ）、補正、履歴取消、手動終了（使用済み/放棄）＆解除、編集・削除
  - 全体履歴画面
  - **店頭提示画面**: 券番号/PIN 拡大表示、バーコード/QR 生成表示、画面点灯維持 (Wake Lock) & 高コントラスト表示
  - 設定画面: カテゴリ管理、Webhook 送信先状態・テスト送信・失敗再送、自動更新状態表示、今すぐ更新確認＆確認ダイアログ付き「今すぐ更新して再起動」、フッター版表示
- [x] PWA 対応 (`manifest.webmanifest`, `sw.js`, アイコン)
  - Service Worker は静的アセットのみキャッシュし、`/api/*`・画像・店頭提示画面・個人情報 HTML はキャッシュしない

### テスト・完了条件
- [x] `go:embed` 配信テスト・`static_dir` オーバーライドテスト
- [x] CSP / X-Frame-Options / Cache-Control ヘッダテスト
- [x] `sw.js` キャッシュポリシー検証テスト（API/画像/提示画面非キャッシュ保証）
- [x] `go test -race ./...` 全パス

---

## Phase 7: セルフアップデート（本体 + 独立 `updater` サービス）・署名・夜間自動適用・ロールバック

### 実装項目
- [x] 署名・検証 (`internal/updater/crypto.go`): SHA-256 `checksums.txt` + Ed25519 / minisign 署名検証（公開鍵ビルド時埋め込み）
- [x] GitHub Releases クライアント (`internal/updater/github.go`)
  - リポジトリビルド時固定埋め込み、HTTPS・許可ドメイン限定・リダイレクト先検証、ETag キャッシュ
  - `stable` (`/releases/latest`) / `prerelease` (draft 除外 SemVer 最新)、`OTOKUMAN_UPDATE_TOKEN`/`VOUCHER_UPDATE_TOKEN` 対応
- [x] `selftest` サブコマンド実装（設定形式・埋め込み静的ファイル・アーキテクチャ・一時 DB マイグレーション検査）
- [x] 本体側更新制御 (`GET /api/update/status`, `POST /api/update/check`, `POST /api/update/apply`, `update`/`upgrade` CLI)
  - 更新ロック（二重実行防止）、メンテナンスモード（書き込み 503）
  - ダウンロード → SHA-256 検証 → 署名検証 → 展開 → `selftest` → 事前バックアップ → 更新計画作成 → IPC で updater 依頼
- [x] 独立 `updater` サービス (`cmd/updater`, `internal/updater/daemon.go`, `internal/updater/ipc_*.go`)
  - 限定 IPC（Windows: 名前付きパイプ + ACL / Unix: ドメインソケット）、固定更新要求メッセージのみ受付
  - 成果物再検証 → サービス停止 → exe 置換 → サービス起動 → `/healthz` 監視 (`health_timeout_sec`) → 確定＆メンテナンス解除
  - 起動/ヘルスチェック失敗時: サービス停止 → 旧 exe ＆更新前 DB 復元 → サービス再起動（ロールバック）
- [x] 夜間自動適用スケジューラ（updater 側）
  - 毎日 `update.apply_time` (03:30 JST)、当日 `backup.time` (03:00 JST) 以降の検証済みバックアップ必須、空き容量チェック、OCR/書き込み待機＆見送り、`catch_up_hours` (12h) 補完、`stable` 限定、監査ログ＆結果 Webhook 通知（通知失敗は更新結果非影響）

### テスト・完了条件（仕様 17.2 段階6 全ケース）
- [x] 正常更新（旧版→新版）と DB・設定・画像の保持テスト
- [x] チェックサム不一致・署名不正・ZIP 破損の拒否テスト
- [x] ダウンロード中断・タイムアウトテスト
- [x] 許可外ホスト・リダイレクト誘導の拒否テスト
- [x] `selftest` 失敗時の中止テスト
- [x] 新版起動失敗／`/healthz` 失敗 → 旧版＋更新前 DB 自動ロールバックテスト
- [x] 更新二重実行拒否・更新中書き込み API 503 テスト
- [x] 同版・旧版・prerelease が対象外となるテスト
- [x] 夜間自動適用テスト（有効/無効・指定時刻・バックアップ未完了見送り・起動後補完期限・多重起動防止・Webhook 通知失敗非影響）
- [x] `go test -race ./...` 全パス

---

## Phase 8: Windows サービス化・セットアップスクリプト・CI/CD・E2E スモーク・最終検証

### 実装項目
- [x] `kardianos/service` による `install` / `uninstall` 実装（`cmd/otokuman`・`cmd/updater`、Windows サービス依存関係対応）
- [x] `scripts/setup.ps1`（管理者権限確認、冪等導入・修復、`-WhatIf`、`-Uninstall` [既定データ保持]、`-KeepData`、`-PurgeData` [誤削除防止パス検証＋確認プロンプト]、Ollama/cloudflared 非削除、ACL 設定、秘密情報非ログ）
- [x] `scripts/verify.ps1`（Windows ネイティブ検証スクリプト）
- [x] `Makefile`（`make verify`: `gofmt`, `go vet`, `staticcheck`, 全テスト, クロスビルド `windows/amd64` / `darwin/arm64` / `linux/amd64` `CGO_ENABLED=0`, E2E スモーク, `go test -race ./...`）
- [x] GitHub Actions (`.github/workflows/ci.yml`, `.github/workflows/release.yml`: 最小権限、SHA 固定、ドラフトリリース→Windows スモーク後公開)
- [x] `README.md`（運用・バックアップ復元・at-least-once 通知仕様・手動復旧手順・実機検証ガイド）と `CHANGELOG.md`

### テスト・完了条件
- [x] E2E スモークテスト（実バイナリ起動→`/healthz`→`/readyz`→登録→分割利用→残高確認→モック通知→バックアップ→再起動時の既存データ保持確認）
- [x] `setup.ps1` 静的検証テスト（アンインストール時のデータ保持・共有依存非削除・`-PurgeData` ガード確認）
- [x] 3ターゲット (`windows/amd64`, `darwin/arm64`, `linux/amd64`) `CGO_ENABLED=0` クロスビルド＋`version`/`selftest` 実行確認
- [x] `make verify` 全段階パス（`gofmt`, `go vet`, `staticcheck`, 全ユニット/結合/E2E テスト, `-race`）

---

## Phase 9: Windows タスクトレイ常駐アプリ（GUI 管理メニュー）

背景:
- Windows の標準配置として実行ファイルを `C:\Program Files\otokuman`、データ・設定を `C:\ProgramData\otokuman` に分離するため、コマンドラインからの `otokuman-ctl.ps1` 操作や `C:\ProgramData\otokuman\config.yaml` の編集が手間になりやすい。
- タスクトレイ常駐アイコンから、日常の運用・設定操作をワンクリックで行えるようにする。

### 実装項目
- [x] タスクトレイ常駐ランチャー（純 Go `CGO_ENABLED=0` + `-H=windowsgui` + Win32 API、単一インスタンス排他、`TaskbarCreated` 自動復旧、状態別カラーアイコン・ツールチップ更新）(`cmd/otokuman-tray`, `internal/tray`)
- [x] トレイメニュー（`otokuman-ctl.ps1` 相当の操作をサブメニュー化）
  - [x] Web UI をブラウザで開く
  - [x] 設定変更（`.yaml` 関連付けエディタまたは `notepad.exe` フォールバックで `C:\ProgramData\otokuman\config.yaml` を開く）
  - [x] config 再読み込み（`otokuman-ctl.ps1 -ReloadConfig`: `otokuman.exe check` で事前検証 → OK のみサービス再起動反映）
  - [x] サービス制御（再起動 / 起動 / 停止 / 稼働ステータス表示、トレイ終了時はサービス継続）
  - [x] 運用メニュー（ヘルスチェック、最新版アップグレード、RapidOCR セットアップ、データ／ログフォルダを開く）
- [x] 権限分離設計（トレイ常駐プロセスは一般ユーザー権限で動作させ、サービス制御・設定編集・アップグレード等のみ UAC 昇格する）
- [x] インストーラ (`install.ps1` / `otokuman-ctl.ps1`)・セルフアップデータ (`internal/updater`)・CI/Release (`Makefile`, `verify.ps1`, `release.yml`) への同梱・自動起動登録／解除・ロック回避置換対応

---

## 将来アイディアメモ
- [ ] OCR の優先言語順設定（例: `ocr.languages: ["ja", "en"]`）— 現状は日本国内の株主優待券・優待乗車券向けに日本語（日本の常用漢字・新字体）固定で最適化済み
