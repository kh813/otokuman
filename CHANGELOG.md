# Changelog

## v0.1.5 (2026-12-21)

- **クーポン利用完了（「Done」）表示の改善と利用日入力の追加**:
  - 使い切り・手動完了時（放棄以外）のステータス表示を「使用済み / 利用終了」から **「利用完了」** に統一し、論理削除（「削除済み」）と明確に区別
  - 一覧画面の上部に件数付きステータス切替タブ（`利用可能` / `✓ 利用完了` / `すべて`）と完了カード表現（左緑ボーダー・`✓ 利用完了` バッジ）を追加。利用完了後に一覧から消えて削除されたように見える問題を解消し、`GET /api/vouchers` に `status_counts` を追加
  - 詳細画面の利用登録フォームに **利用日 (`type="date"`)** 入力欄を追加し、バックエンド (`RecordUsage`) で `YYYY-MM-DD` / RFC3339 形式の妥当性検証を実施
  - 詳細画面で利用完了時には完了バナー（履歴が保持され削除されていない旨）を表示し、利用完了時のトースト通知および削除ボタンの表現（誤登録削除用であることを明記・完了済み画面では控えめなアウトライン表示）を整理

## v0.1.4 (2026-12-17)

- **セキュリティ強化（SSL/HTTPS 対応＋アプリ組み込み Basic 認証パスワードロック）**:
  - **SSL/HTTPS 対応 (`internal/tlsutil`)**: `config.yaml` の `server.tls.enabled: true`（または Web 設定画面の「セキュリティ設定」カード）で HTTPS を有効化可能。`cert_file` / `key_file` を未指定の場合は `DATA_DIR/certs/selfsigned.crt`・`selfsigned.key`（ECDSA P-256、10 年有効、`localhost` / ホスト名 / `127.0.0.1` / LAN IPv4 SAN 付き）を自動生成して利用し、任意の証明書・秘密鍵へいつでも差し替え可能
  - **アプリ組み込みパスワードロック（Basic 認証）(`internal/auth`, `internal/security`, DB マイグレーション `0003_auth_basic.sql`)**: Web 設定画面からユーザー名・パスワード（PBKDF2-HMAC-SHA256・ランダムソルト・定数時間比較・連続 5 回失敗で 30 秒 IP ロックアウト）を登録して即時有効化／解除可能。`config.yaml` (`auth.mode: basic`) やパスワード忘れ救済 CLI (`otokuman.exe passwd --disable` / `--password` / `--hash`) にも対応
  - `updater.exe`・`otokuman-tray.exe`・`otokuman-ctl.ps1`・`otokuman check`・CSRF Origin 検証すべてを HTTPS（自己署名証明書含む）および Basic 認証に完全対応

## v0.1.3 (2026-12-17)

- **OCR 文字起こしの日本語専用化・中国語簡体字の混入防止（三層対策）**:
  - RapidOCR の Python 実行環境を公式 `rapidocr` + `onnxruntime` の**日本語専用認識モデル** (`japan_PP-OCRv4_rec_mobile.onnx` / `LangRec.JAPAN`・日本語 4,401 字辞書) へ切り替え、`--setup-rapidocr` 実行時に日本語モデルを事前ダウンロード・権限付与するよう更新（旧 `rapidocr_onnxruntime` 環境との後方互換も維持）
  - Ollama VLM および RapidOCR+Ollama ハイブリッド分析プロンプトに「日本語（日本の常用漢字・新字体）のみで出力・中国語簡体字禁止」ルールを明記
  - Go 側正規化パイプライン (`internal/ocr/ja_normalize.go`) に中国語簡体字・旧字体（鉄道・株主優待券で頻出する `乘`→`乗`、`车`→`車`、`铁`→`鉄`、`驿`→`駅`、`发`→`発`、`优`→`優`、`东`→`東` 等）から日本漢字（新字体）への自動変換フィルタを追加
  - 将来のアイディアとして OCR 優先言語順の設定を `otokuman_v0.5.md` / `otokuman_todo.md` / `config.yaml.example` に追記

## v0.1.2 (2026-12-14)

- **Web 設定画面から Webhook URL（Google Chat / Slack）を登録・更新・削除できる機能を追加**:
  - SQLite DB に `notify_destination_secrets` テーブルを追加（マイグレーション `0002_notify_secrets.sql`、自動バックアップ・復元対象に含まれる）
  - Web UI の「Webhook 通知設定・テスト」カードにパスワード形式（Write-Only）の Webhook URL 入力欄・保存・削除ボタンを追加し、保存後は一部マスキング表示（例: `https://chat.googleapis.com/v1/***`）のみ返却
  - 既存の許可ホスト検証（`chat.googleapis.com` / `hooks.slack.com`・HTTPS/443 限定・ログ非出力）を保存時にも適用。環境変数が設定されている場合は引き続き環境変数を優先

## v0.1.1 (2026-12-14)

- **Windows タスクトレイ常駐アプリ (`otokuman-tray.exe`) を追加**:
  - 純 Go (`CGO_ENABLED=0`, `-H=windowsgui`, Win32 API) で軽量なタスクトレイ常駐ランチャー (`cmd/otokuman-tray`, `internal/tray`) を実装し、`otokuman-win-x64.zip` へ同梱
  - 稼働状態（緑: 稼働中 / 橙: 一部機能低下 / 赤: 停止中）のリアルタイムアイコン・ツールチップ表示、単一インスタンス排他、`TaskbarCreated` 自動復旧に対応
  - クリック／右クリックメニューから Web UI 起動、`config.yaml` 編集（関連付けエディタまたは `notepad.exe` フォールバック＋UAC 昇格）、安全な設定再読み込み (`-ReloadConfig`)、サービス操作（再起動／起動／停止／ステータス）、メンテナンス（`check`／アップグレード／RapidOCR／フォルダを開く）を実行可能
  - `otokuman-ctl.ps1` に `-ReloadConfig` / `-NoTray`、ログオン時自動起動登録 (`HKLM\...\Run`)・アンインストール時解除、通常停止時のトレイ維持・更新時のみロック解除＆再起動を追加
  - Web UI / 夜間自動アップデータ (`internal/updater`) にも `otokuman-tray.exe` 同期更新と Windows 実行中 exe リネーム退避フォールバックを追加

## v0.1.0 (2026-12-14)

- **初期 PoC マイルストーンリリース (`0.0.x` → `0.1.0`)**:
  - 優待券・ポイント残高管理のコア機能（Web UI / PWA・店頭提示画面・符号付き残高履歴・ローカル OCR [RapidOCR + 軽量 Ollama ハイブリッド / VLM]・Webhook 期限通知・自動バックアップ＆復元・署名付きセルフアップデート）と Windows / macOS / Linux のワンライナー導入基盤が実機動作確認を完了
  - Windows 既定配置を `C:\Program Files\otokuman`（実行ファイル）および `C:\ProgramData\otokuman`（設定・データ分離）として確定

## v0.0.27 (2026-12-14)

- **Windows 既定のワンライナー導入先を `C:\Program Files\otokuman` へ変更（データ分離先 `C:\ProgramData\otokuman` は継続）**:
  - `install.ps1`、`otokuman-ctl.ps1`、`internal/paths/paths.go` の Windows 既定 `INSTALL_DIR` を `C:\Program Files\otokuman` に変更（実行ファイル自身の配置フォルダを既定とする単一デプロイ先原則・別フォルダ非複製は維持）
  - 不要な旧パス自動移行・自動削除・残存警告コードを削除し、インストーラと管理スクリプトを簡素化
- **Windows PowerShell 5.1 完全互換・安定性強化**:
  - `install.ps1` を純 7-bit ASCII・BOM なし・関数ラップ・ハッシュテーブルスプラッティング形式に刷新し、PowerShell 5.1 の `irm ... | iex` および `-File` の全経路で動作するよう修正
  - ダウンロード／`pip`／外部プロセス待機にタイムアウト・進捗表示・スピナーを追加し、RapidOCR 構成時の不要な Ollama VLM 自動取得をスキップしてセットアップのハングを解消
  - リポジトリ全体の文字コード・BOM・改行コード・PS 5.1 互換性を自動検査するルール (`AGENTS.md`, `.gitattributes`, `scripts/setup_ps1_test.go`) を導入
- **将来計画のドキュメント化**:
  - Windows タスクトレイ常駐アプリ（`otokuman-ctl.ps1` 相当の操作・エディタでの `config.yaml` 編集・サービス再起動・config 再読み込み等のサブメニュー）の計画を `README.md`・`otokuman_v0.5.md`・`otokuman_todo.md` に追記

## v0.0.26 (2026-12-14)

- **3 OS 統一のワンライナー導入と単一デプロイ先アーキテクチャへ刷新**:
  - `install.ps1`（Windows: 既定 `C:\otokuman`）および `install.sh`（macOS / Linux: 既定 `/opt/otokuman`）を追加。一時フォルダ（`%TEMP%` / `/tmp`）で SHA-256 検証および `selftest` を完了してから単一デプロイ先へ直接展開し、`Downloads` フォルダにゴミを残さない導入を実現
  - `C:\Program Files\otokuman` への複製配置を廃止し、Go 本体 (`internal/paths/paths.go`) および `otokuman-ctl.ps1` の既定 `INSTALL_DIR` を実行ファイル／スクリプト自身の配置先に統一（macOS / Linux と同一設計）
  - どのフォルダからでも `otokuman-ctl --status` 等を実行できるよう、Windows では `otokuman-ctl.cmd` ラッパー＋システム `PATH` 登録、macOS / Linux では `/usr/local/bin/otokuman-ctl` シンボリックリンク（実体フォルダ解決対応）を導入
  - 既に別フォルダで稼働中のサービスがある場合の重複配置ガード (`Assert-NoConflictingServiceInstallDir`)、旧 `C:\Program Files\otokuman` 残存時の警告、`icacls` の一般ユーザー読取 (`Users:RX`) 維持、`--uninstall` 時の安全なフォルダ保持を追加
  - Web UI セルフアップデート (`internal/updater`) が `otokuman.exe` / `otokuman` 更新確定時に同じ `INSTALL_DIR` の `otokuman-ctl.ps1` / `otokuman-ctl.sh` も同時更新するよう同期対応

## v0.0.25 (2026-12-13)

- **管理スクリプトを `otokuman-ctl.ps1`（Windows）/ `otokuman-ctl.sh`（macOS / Linux）に改名し、バイナリと同階層（ルート直下）へ配置**:
  - 配布 ZIP 内の `scripts/` フォルダを廃止し、`otokuman.exe` / `otokuman` と同じ直下に `otokuman-ctl.ps1` / `otokuman-ctl.sh` を配置（`.\otokuman-ctl.ps1 --upgrade` / `./otokuman-ctl.sh --setup-rapidocr` で実行可能）
  - インストールおよびアップグレード時に `INSTALL_DIR\otokuman-ctl.ps1` も自動配置・自己更新するよう更新し、`INSTALL_DIR` 直下から実行した場合の同一ファイル上書きも安全にガード
  - `README.md`、Web 管理画面の案内、`otokuman check` の案内、CI / Release ワークフローおよび全自動テストを新名称・新配置に更新

## v0.0.24 (2026-12-13)

- **YAML インデント破損（`yaml: line 17: did not find expected key`）を根本修正＆自動修復**:
  - Web UI / Go が保存した 4 スペースインデントの `config.yaml` に対して `scripts/setup.ps1` / `scripts/setup.sh` が 2 スペースで `python_bin:` や `model:` を追記して YAML 構文エラーを引き起こす不具合を修正し、既存の `ocr:` セクションのインデント幅を自動検出して維持するよう改善
  - すでに不整合が生じた `config.yaml` を `--upgrade` / `--setup-rapidocr` / `--restart` / `--start` 実行時に自動検出・修復する `Repair-ConfigOcrIndentation` を追加
  - `internal/config/config.go` の YAML 出力も `config.yaml.example` と揃えた 2 スペースインデントに統一
- **他社製 `updater.exe`（Acronis 等）の誤検出・終了試行を防止**:
  - `scripts/setup.ps1` のプロセス検出 (`Test-IsOtokumanProcess` / `Get-OtokumanProcesses`) を厳格化し、`updater.exe` は `INSTALL_DIR` または `otokuman` 配下のパスのみを対象とするよう修正
- 4 スペース YAML・破損インデント修復・他社製 `updater.exe` 除外の回帰テストを Go / PowerShell (`setup.Tests.ps1`) / Shell (`setup_sh_test.sh`) に追加

## v0.0.23 (2026-12-13)

- アプリ専用 Python 仮想環境パスを分かりやすい **`INSTALL_DIR/venv`**（Windows: `venv\Scripts\python.exe`、macOS/Linux: `venv/bin/python3`）に統一（旧 `ocr-venv` とも自動互換）
- Windows `scripts/setup.ps1 --setup-rapidocr` で、`INSTALL_DIR\python` と `INSTALL_DIR\venv` に `icacls ... /T` で再帰的に `LocalService` 実行権限を付与するよう修正（Windows サービス実行時の権限起因エラーを解消）
- `internal/ocr/rapidocr.go` で `config.yaml` に古い存在しない `python_bin` が残っていても自動的に `INSTALL_DIR/venv` へフォールバック探索するよう修正し、未検出時は期待パスを明示
- macOS / Linux の `scripts/setup.sh` はシステムに導入済みの Python 3 (`3.9〜3.13` + `venv`) を優先活用して即座に `INSTALL_DIR/venv` を構築し、未導入・不足時のみポータブル Python を自動フォールバック取得するよう最適化

## v0.0.22 (2026-12-13)

- **インストール不要のポータブル Python 3.12 (`astral-sh/python-build-standalone`) 方式へ刷新（Windows / macOS / Linux 全対応）**:
  - システムへの Python インストール（`winget` 等）に一切依存せず、Go バイナリと同じ `INSTALL_DIR` 配下へポータブル Python (`INSTALL_DIR/python`) を SHA-256 検証付きでダウンロード・展開し、同階層に専用 venv (`INSTALL_DIR/ocr-venv`) を作成して `rapidocr-onnxruntime` を導入
  - Go バイナリ (`internal/ocr/rapidocr.go`) も自身の配置先ディレクトリと同階層の `ocr-venv` を最優先で自動検出するよう改善（Windows の `LocalService` 権限トラブルも根絶）
  - macOS / Linux 向けセットアップスクリプト `scripts/setup.sh` を追加し、macOS / Linux 配布 ZIP に同梱
- **3 OS 実機 E2E テストスイートを構築**:
  - `scripts/setup_sh_test.sh`（macOS ローカル & Linux CI でポータブル Python ダウンロード→展開→venv→`rapidocr-onnxruntime`→実画像推論→`otokuman check` まで実機検証）
  - `scripts/setup.Tests.ps1`（Windows CI でポータブル Python ダウンロード→展開→venv→`rapidocr-onnxruntime`→実画像推論→`otokuman.exe check` まで実機検証）

## v0.0.21 (2026-12-13)

- `scripts/setup.ps1` の引数解析を対話 PowerShell 5.1 プロンプトおよび複数の GNU 風 `--...` オプション併用（例: `--setup-rapidocr --skip-ollama`, `--force-upgrade --reset-config`）へ完全対応し、エラーメッセージに実行中 `setup.ps1` のバージョンとパスを表示するよう改善
- `pip install` / `python` 実行時に PowerShell 5.1 の stderr 警告で誤停止しないよう修正
- `scripts/setup.Tests.ps1` に実際の対話 PowerShell 呼び出し (`powershell.exe -Command`) の実機テストを追加

## v0.0.20 (2026-12-13)

- **RapidOCR（Python 高速文字起こし）＋ Ollama 軽量テキスト LLM（項目分析）ハイブリッド構成**を実装:
  - 画像の文字起こしはローカル Python `rapidocr-onnxruntime`（約 50MB・1〜2 秒）で高速実行
  - 抽出したテキストのみ（画像なし）をローカル Ollama の軽量テキストモデル（`qwen2.5:3b` / `qwen2.5:1.5b` 等）に渡して、発行元・券種名・金額/ポイント/枚数・有効期間・利用条件・ジャンルを 1〜3 秒で高精度に構造化分類
  - Ollama が停止中または未設定の場合は自動的に Go ルールベースパーサーへフォールバック
- Web 管理画面（設定タブ）から、RapidOCR 選択時にも項目分析に使う Ollama テキストモデル（またはルール解析のみ）を 1 クリックで選択・即時反映できるよう改善
- `scripts/setup.ps1 --setup-rapidocr` が Ollama 導入済み環境では軽量テキスト分析モデル (`qwen2.5:3b` / `qwen2.5:1.5b`) も自動セットアップし、`-SkipOllama` で RapidOCR 単体の超軽量セットアップにも対応

## v0.0.19 (2026-12-13)

- 高速・軽量なローカル Python OCR エンジン **`RapidOCR (rapidocr-onnxruntime)`** プロバイダ (`ocr.provider: rapidocr`) を追加（約 50MB・数十秒でセットアップ完了・CPU のみでも 1〜3 秒で文字起こし・完全ローカル処理）
- 日本語優待券・商品券・ポイント券向けの座標ベース構造化パーサー (`internal/ocr/text_parser.go`) を実装（発行元・券種名・金額/ポイント/枚数・和暦/西暦の有効期間・券番号・利用条件・ジャンル推定を自動抽出）
- Web 管理画面（設定タブ）から OCR エンジン（`RapidOCR` / `Ollama`）を即時切り替え＆`config.yaml` へ保存できる機能を追加
- `scripts/setup.ps1 --setup-rapidocr` を追加（Python 検出/自動導入・専用仮想環境 `DATA_DIR\ocr-venv` 作成・`rapidocr-onnxruntime` インストール・サービス権限設定・`config.yaml` 自動反映・サービス再起動まで一括実行）

## v0.0.18 (2026-12-13)

- 写真撮影・アップロード後の文字起こし処理中に、回転スピナー・アニメーションプログレスバー・待機/実行ステータス・リアルタイム経過秒数カウントアップを表示する「文字起こし中」インジケータを追加（完了時には所要秒数とトースト通知を表示）
- Ollama VLM リクエストに `think: false` および `num_predict: 512` を設定し、不要な思考トークンや冗長出力による遅延を抑制

## v0.0.17 (2026-12-13)

- iPhone / スマホ端末からの新規登録時に、ネイティブカメラを直接起動できる「📷 カメラで撮影」ボタン（`capture="environment"`）と「🖼️ 写真を選択」ボタンを表示するよう改善（PC ブラウザでは従来のファイル選択のみを表示）
- iPhone 撮影画像向けに `<img>` + `URL.createObjectURL` による Canvas JPEG 変換フォールバックを追加
- OCR 未設定バナーに「OCR モデル設定」ショートカットボタンを追加し、設定画面のモデル選択カードへ 1 クリックで移動できるよう改善
- `scripts/setup.ps1` の `Set-ConfigOcrModel` を堅牢化（`config.yaml` に `model:` 行が欠落している場合でも自動挿入）

## v0.0.16 (2026-12-13)

- `scripts/setup.ps1` で `--upgrade` (`-Upgrade`) と `--force-upgrade` (`-ForceUpgrade`) の挙動を明確に分離:
  - `--upgrade`: 正常導入済み環境向けに、サービスを一時停止→最新版バイナリへ入れ替え→サービス再起動（すでに最新版稼働中ならスキップ、破損・未登録時は `--force-upgrade` を案内）
  - `--force-upgrade`: バイナリ破損・欠損・サービス未起動・未登録・異常状態でも、ディレクトリ/ACL 修復・強制バイナリ置換・Windows サービス強制再登録 (`-ForceReRegister`) を行って確実に起動
- `--upgrade`, `--force-upgrade`, `--uninstall`, `--stop`, `--status`, `--version`, `--help` のハイフン 2 つ形式の PowerShell 5.1 実実行テストを `scripts/setup.Tests.ps1` に追加

## v0.0.15 (2026-12-13)

- `scripts/setup.ps1` のバグを徹底修正・リファクタリング:
  - ハイフンなしサブコマンド（`setup.ps1 uninstall` / `restart` / `start` / `stop` / `status` / `upgrade` / `setup-ocr` / `version` / `help`）を正しく認識し、それ以外の不明な引数・スペルミス・矛盾オプションを赤字エラー＋終了コード 2 で確実に拒否
  - Windows サービス (`otokuman` / `otokuman-updater`) の登録先実行パス (`ImagePath`) が `INSTALL_DIR` と異なる場合（例: 展開先フォルダの古い `otokuman.exe` を指している場合）を自動検出して再登録・修復
  - ポート待ち受け中の全 `otokuman*` / `updater*` プロセスを `Get-NetTCPConnection` + プロセス検査で確実に停止・診断し、`-ForceUpgrade` 後に `/healthz` の実バージョンが期待タグと一致しない場合は診断情報を表示してエラー終了
  - `-ForceUpgrade` / セットアップ後に `DATA_DIR/update_state.json` を最新バージョンへ同期（古いメンテナンス状態や更新通知残りを解消）
  - `-Uninstall` の冒頭で稼働サービス・手動プロセスを完全に停止してから解除・ファイル削除を実行（アクセス URL 等を誤表示しない）
  - 通常セットアップ時の `-ResetConfig` が `Invoke-OcrAutoSetup` の後に `config.yaml` を上書きして `ocr.model` を消していた順序バグ、および `-OcrModel` 単独指定時にフルセットアップへ落ちていたバグを修正
  - `-Version` / `-Help`（一般権限可）を追加し、スクリプト自身のバージョンも表示
- Windows PowerShell 5.1 で実行される包括的テストスイート (`scripts/setup.Tests.ps1`) を新規追加し、`scripts/verify.ps1`（Windows CI）に組み込み

## v0.0.14 (2026-12-13)

- `scripts/setup.ps1` のアップデート (`-ForceUpgrade`)・セットアップ・サービス起動/再起動完了時に、**更新前バージョン / インストール済みバイナリバージョン / 稼働中サービス (`/healthz`) の実際のバージョン**を枠付きサマリーで分かりやすく表示し、期待バージョンとの一致判定 (`[更新確認 OK]` / 不一致警告) を行うよう改善

## v0.0.13 (2026-12-13)

- `scripts/setup.ps1` にサービス管理オプションを追加:
  - `-Restart` (`--restart`): サービスおよび手動起動プロセスを整理したうえで `otokuman` / `otokuman-updater` を再起動し、`/healthz`（稼働バージョン）とアクセス URL を表示
  - `-Start` (`--start`): サービスを起動
  - `-Stop` (`--stop`): サービスおよび手動起動プロセスを停止
  - `-Status` (`--status`): サービス状態・稼働プロセス・稼働バージョン・OCR 状態・アクセス URL を表示（一般権限でも実行可能）
- `-ForceUpgrade`・`-SetupOcr`・通常セットアップ完了時のサービス再起動を共通ヘルパー (`Stop-OtokumanRuntime` / `Restart-OtokumanServices`) に統一し、停止完了待機・未登録サービスの自動登録・最大 12 秒の `/healthz` バージョン検証を自動化

## v0.0.12 (2026-12-13)

- `otokuman.exe` / `updater.exe` 全サブコマンドで無効なオプション・余分な引数を厳格に拒否し、日本語エラーと正しい使い方を表示して停止（終了コード 2）するよう修正
- `scripts/setup.ps1` に `PositionalBinding = $false` と `ValueFromRemainingArguments` チェックを追加し、無効なオプション・スペルミス・不正な組み合わせを赤字の日本語アラートで即座に停止するよう修正（Windows CI で検証済み）

## v0.0.11 (2026-12-13)

- Web 管理画面（設定画面）から Ollama に導入済みのモデル一覧を取得・選択し、サービス再起動なしで即時反映＆`config.yaml` へ保存できる機能を追加 (`GET /api/ocr/models`, `PUT /api/ocr/model`)

## v0.0.10 (2026-12-13)

- 上部バナーの「更新を確認」クリック時に設定画面のアップデート欄へ確実にスクロールするよう修正（すでに設定画面を開いている場合も動作）
- 「今すぐ確認」および「今すぐ更新して再起動」押下時に進捗・結果メッセージを画面内へ即時表示し、再起動完了後に自動リロードするよう改善
- Service Worker の静的アセット取得をネットワーク優先 (network-first) に変更し、アップグレード後に古い JS がキャッシュ残りしないよう改善

## v0.0.9 (2026-12-13)

- `scripts/setup.ps1` に PC ハードウェア診断（CPU / RAM / GPU・VRAM / 空き容量）に基づく推奨 OCR モデル自動選定＆セットアップ機能（`-SetupOcr` / `-OcrModel`）を追加
  - RAM 24GB 以上または VRAM 8GB 以上: `qwen2.5vl:7b`
  - RAM 12GB 以上または VRAM 4GB 以上: `qwen2.5vl:3b`
  - 省メモリ環境: `gemma3:4b`
- Ollama 自動起動・`ollama pull`・`config.yaml` の `ocr.model` 自動設定・`otokuman` サービス再起動・`/readyz` OCR 疎通確認まで一括実行

## v0.0.8 (2026-12-13)

- `config.yaml.example` の既定値から未設定時の Cloudflare ダミードメインを除去 (`team_domain: ""`) し、ローカル／LAN IP アクセス向け設定を明確化
- `scripts/setup.ps1` に `-ResetConfig` (`--reset-config`) を追加し、`--force-upgrade` 時に `otokuman` / `otokuman-updater` サービスを自動起動して `/healthz` 応答と LAN IP アクセス URL を表示するよう改善

## v0.0.7 (2026-12-13)

- ローカル／同一 LAN 内の IP からそのままアクセスできるよう既定設定を `server.listen: "0.0.0.0:8080"`・`auth.mode: none` に変更（Cloudflare Access JWT 認証は `auth.mode: cf_access` で引き続き任意有効化可能）
- LAN プライベート IP 経由の同一オリジン書き込みを CSRF 検証で許可（外部オリジンは引き続き拒否）
- `scripts/setup.ps1` で LAN 内 (LocalSubnet) ポート 8080 許可規則を作成し、サービス自動起動＋ローカル/LAN アクセス URL を表示
- `otokuman serve` 起動時にローカル URL と LAN IP URL を一覧表示
- `updater` の `/healthz` 監視が `0.0.0.0` 待ち受け時にも Windows 上で `127.0.0.1` へ接続するよう修正

## v0.0.6 (2026-12-13)

- `config.yaml.example` をリポジトリおよび全 OS のリリース配布 ZIP に同梱（スキーマ自動検証テスト付き）

## v0.0.5 (2026-12-13)

- `scripts/setup.ps1` に `-ForceUpgrade`（別名 `--force-upgrade`）を追加（GitHub Releases から最新版 ZIP を直接取得し、SHA-256 検証・`selftest`・サービス一時停止・バイナリ置換・`setup.ps1` 自身の更新・`check` を自動実行。既存データは保持）

## v0.0.4 (2026-12-13)

- `scripts/setup.ps1` で Ollama 導入済み判定を `PATH` だけでなく標準インストール先 (`%LOCALAPPDATA%\Programs\Ollama\ollama.exe` 等) も確認するよう修正し、再実行時に `OllamaSetup.exe` を無駄に再ダウンロードする問題を解消
- `winget` の「導入済み / アップグレードなし」終了コードを正常扱いとし、`-SkipOllama` オプションを追加
- 再セットアップ時に稼働中サービスを一時停止してからバイナリを上書き配置するよう改善

## v0.0.3 (2026-12-13)

- Windows のドライブレター付きパス (`C:\...`) で SQLite URI が `file://C:/...` となり `invalid uri authority: C:` エラーになる不具合を修正 (`file:///C:/...` 形式へ正規化)
- `otokuman serve` 起動時および `scripts/setup.ps1` 完了時にローカル URL (`http://127.0.0.1:8080/`) と起動手順を表示
- Windows のルート相対パス (`/etc/...` 等) を `SafeJoinData` で厳格に拒否するよう強化
- `scripts/verify.ps1` およびリリーススモーク検証でネイティブコマンドの終了コードを厳格に検査するよう修正

## v0.0.2 (2026-12-13)

- `otokuman-win-x64.zip` に `scripts/setup.ps1` を同梱
- `scripts/setup.ps1` が `-BinarySourceDir` 未指定時でも展開フォルダ内の `otokuman.exe` / `updater.exe` を自動検出して配置するよう改善

## v0.0.1 (2026-12-13)

- 初回リリース（仕様書 `otokuman_v0.5.md` 準拠）
- 純 Go (`modernc.org/sqlite`, `CGO_ENABLED=0`) による SQLite WAL 永続化・マイグレーション・残高検算 (`check`)
- Cloudflare Access JWT (JWKS キャッシュ・未知 `kid` 再取得)・Origin/CSRF 検証・セキュリティヘッダ・メンテナンスモード
- 画像アップロード検証（マジックバイト・画像爆弾対策・EXIF 補正＆完全除去・UUID・重複検知・24h tmp 掃除）・純 Go バーコード/QR 解析・ローカル Ollama / OpenAI 互換 OCR 連携
- Slack / Google Chat Incoming Webhook 期限通知スケジューラ（送信先別独立状態・複数閾値跨ぎ `skipped`・自動再試行・テスト送信・手動再送）
- `VACUUM INTO`＋画像ハッシュ検証付きバックアップ＆復元
- 日本語モバイルファースト PWA Web UI・元画像並列 OCR 確認画面・店頭提示画面（バーコード生成＆Wake Lock）
- 独立 `updater` サービスによる Ed25519 署名検証・`selftest`・事前バックアップ・置換・`/healthz` 監視・自動ロールバック・Stable 夜間自動適用
- Windows サービス化 (`kardianos/service`)・冪等 `setup.ps1`・`verify.ps1`・`Makefile`・GitHub Actions CI/Release ワークフロー
