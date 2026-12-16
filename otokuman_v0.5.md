# 優待券・ポイント残高管理アプリ 仕様書（v0.4）

版：v0.4（レビュー反映ドラフト）／更新日：2026-12-13／前版：v0.3

※ `<APP_NAME>` と `APP_` は仮の識別子。正式アプリ名の決定後に置換する。

## 0. 変更履歴

**v0.3 → v0.4**

- Slack／Google Chat Incoming Webhook の仕様を明文化。送信先単位の配信状態・再試行・テスト・障害分離を定義。
- Windows の実行ファイル配置場所と可変データ保存場所を分離し、サービス実行アカウントと権限を明確化。
- セルフアップデートを別プロセスの updater による停止・置換・起動・監視方式に変更。実行中プロセス自身による exe 置換を前提にしない。
- 通知の exactly-once は保証できないため at-least-once と明記。送信先ごとの重複防止キーと再試行状態を追加。
- ヘルスチェックを liveness と readiness に分離。Ollama 停止だけでアプリ全体や更新を失敗扱いにしない。
- Windows ネイティブ環境でのローカル検証、GitHub Actions、実機・スマホのリリース前試験を具体化。
- SQLite バックアップと画像の整合性、Webhook リダイレクト、JWT 検証、PWA キャッシュのセキュリティ要件を補強。
- 「使用済み」と「放棄」を区別する終了理由を追加。


**v0.1 → v0.2**

- OCR を Python から **Ollama（ローカルVLM）を Go から HTTP 呼び出し**する方式に変更。Python・venv・WSL・Docker は使わない。
- データモデルを見直し。発行元・券番号・複数画像・符号付き履歴・論理削除・通知ログを追加し、`is_used` は廃止して状態を導出する。
- 通知は **Webhook のみ**。メール通知は行わない（スパム判定対策）。
- セキュリティ（Cloudflare Access 必須、JWT 検証、127.0.0.1 リッスン、アップロード制御）を必須要件化。
- セットアップスクリプト、受け入れ基準、実機検証計画を追加。

**v0.2 → v0.3**

- セルフアップデート（GitHub Releases からの取得・検証・置換・再起動・ロールバック）を追加（16 章）。
- ローカルで全テストに合格してから GitHub Actions に送るリリース手順を追加（17 章）。
- 通知先を Google Chat と Slack の Incoming Webhook に決定（Discord と generic は廃止）。複数の送信先へ同時に送る。
- UI を日本語のみとし、対象を日本の株主優待・各種クーポンに限定。多言語対応は行わない。
- 外向き通信に GitHub Releases（更新の確認・取得）を追加。

## 1. 目的とスコープ

株主優待券・各種優待券・ポイントを、スマートフォンから登録・検索・管理する。券面を撮影すると、ローカルの画像認識モデルが内容を読み取って入力欄を自動補完する。

**対象（In）**

- 券・ポイントの登録、編集、論理削除
- 写真アップロードと OCR による自動入力（ユーザーが必ず確認・修正して確定）
- 分割利用（10000pt を複数回に分けて使う等）の履歴と残高管理
- ジャンル、ステータス、キーワードによる検索・並び替え
- 有効期限の Webhook リマインド（Slack／Google Chat の Incoming Webhook。送信先ごとに設定・テスト・結果管理）

**対象外（Out）**

- 複数ユーザー・家族共有・権限管理
- 株価・銘柄情報との連動
- メール通知、外部の OCR／LLM API の利用
- 日本国外の優待・クーポン制度、外貨、多言語対応（UI は日本語のみ）
- オフライン動作（将来検討）

## 2. 前提・設計方針

- 開発は macOS、運用は **Windows Native**（Intel Core Ultra 搭載 NUC、RAM 32GB）。
- **外部の OCR／LLM API は使わない**。券面画像・OCR結果は自宅サーバの外に送信しない。許可する外向き通信は Cloudflare Tunnel／Access、Slack・Google Chat の通知 Webhook、GitHub Releases（更新確認・取得）のみ。
- **Python に依存しない**。Go 単体バイナリ（`CGO_ENABLED=0`）と Ollama の2つで動く。
- 対象は日本の株主優待・各種クーポン・ポイント。**UI・通知・エラーメッセージは日本語のみ**（金額は円、和暦の期限表記に対応）。多言語化の仕組みは入れない。
- 利用者は1人。ただし公開経路には認証を必須とする。
- OCR が失敗しても、画像保存と手動入力による登録は常に可能とする。
- 金額・ポイント・枚数はすべて整数で扱う。時刻は JST（`Asia/Tokyo`）固定。

## 3. システム構成

```text
スマホ(PWA) -HTTPS-> Cloudflare Access -Tunnel-> cloudflared
   -> webapp.exe (127.0.0.1:8080)
        |-> SQLite / 画像 / 設定 / バックアップ（ProgramData 配下）
        |-> Ollama (127.0.0.1:11434) : OCR（任意依存）
        `-> Slack / Google Chat Incoming Webhook（外向き HTTPS）

Windows Service：webapp.exe（低権限アカウント）
Windows Service：updater.exe（LocalSystem。限定された名前付きパイプ経由の更新要求のみ受け付ける）
```

### 3.1 技術スタック

| 区分 | 採用 |
| --- | --- |
| 言語・サーバ | Go（標準 `net/http`）、シングルバイナリ |
| DB | SQLite（`modernc.org/sqlite`、純Go。`mattn/go-sqlite3` は CGO 必須のため使わない） |
| 画像処理 | `disintegration/imaging` 等（リサイズ・EXIF 回転補正・EXIF 除去） |
| バーコード／QR | `gozxing` 等（純Go） |
| OCR | Ollama の VLM（画像入力対応モデル） |
| サービス化 | Windows Service（`kardianos/service`）。サービス管理方式は一つに統一し、NSSM との二重対応はしない |
| 更新補助 | `updater.exe`（Windows Service、LocalSystem。限定 IPC 経由で更新要求を受け、署名検証後に本体を置換） |
| フロント | レスポンシブ Web UI（PWA）。静的ファイルは本番 `go:embed`、開発時は環境変数で外部ディレクトリを優先 |
| 設定 | `config.yaml`＋環境変数（秘密情報は環境変数） |

### 3.2 責務分担

- **Go 本体**：HTTP／API、認証検証、画像保存・前処理、CRUD、残高計算、検索、リマインドのスケジューラ、Webhook 送信、Ollama 呼び出し、起動時初期化とマイグレーション。
- **Ollama**：画像からの文字起こしと構造化抽出のみ。DB や画像ファイルには直接触れない。
- **ブラウザ**：撮影、HEIC→JPEG 変換とリサイズ（アップロード前）、入力フォーム、確認画面。

## 4. ディレクトリ構成と起動時初期化

実行ファイルの配置場所 `INSTALL_DIR` と、書き込み可能なデータ保存場所 `DATA_DIR` を分離する。カレントディレクトリには依存しない。

```text
C:\Program Files\<APP_NAME>\          # INSTALL_DIR（管理者のみ書き込み）
|-- webapp.exe
|-- updater.exe
|
C:\ProgramData\<APP_NAME>\             # DATA_DIR（サービスアカウントに必要最小限の変更権限）
|-- config.yaml
|-- app_data.db                       # SQLite 本体（-wal / -shm も同居）
|-- uploads/
|   |-- images/                        # 確定済み画像（UUID 名）
|   `-- tmp/                           # 未確定画像（24時間経過で自動削除）
|-- backups/
|-- logs/
|-- update/
`-- update_state.json

開発時は環境変数で INSTALL_DIR／DATA_DIR を一時ディレクトリに変更できる。
```

**起動時の処理（`webapp.exe serve`）**

1. `INSTALL_DIR` と `DATA_DIR` を解決し、DATA_DIR 配下の不足ディレクトリを作成する。
2. DATA_DIR の `config.yaml` がなければデフォルトを生成する。既存ファイルは上書きしない。
3. DB を開き、`PRAGMA` を設定し、未適用マイグレーションを適用する（適用前に自動バックアップ）。既存 DB の初期化・上書きはしない。
4. Ollama への疎通とモデルの存在を確認する（失敗しても起動は継続し、OCR のみ無効化して画面に表示）。
5. `uploads/tmp/` の期限切れファイルを掃除する。
6. リマインドのスケジューラを起動し、取りこぼし分を補完実行する（8章）。
7. `127.0.0.1` で待ち受けを開始する。

**アップデート時**：`webapp.exe`（必要なら静的ファイル）だけを差し替える。`app_data.db`、`uploads/`、`config.yaml` は触らない。

## 5. データモデル（SQLite）

### 5.1 DDL

```sql
PRAGMA foreign_keys = ON;   -- 接続ごとに必須

CREATE TABLE categories (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  sort_order INTEGER NOT NULL DEFAULT 0
);
-- 初期値: 外食・飲食 / 交通 / 買い物・日用品 / レジャー・宿泊 / サービス / その他

CREATE TABLE vouchers (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  issuer TEXT NOT NULL,               -- 発行元（会社名など）
  title TEXT NOT NULL,                -- 券種名・内容
  category_id INTEGER REFERENCES categories(id),
  kind TEXT NOT NULL CHECK (kind IN ('ticket','points','amount')),
                                      -- ticket=枚数, points=ポイント, amount=金額券
  initial_amount INTEGER NOT NULL CHECK (initial_amount >= 0),
  remaining_amount INTEGER NOT NULL CHECK (remaining_amount >= 0),
  unit TEXT NOT NULL DEFAULT '円',    -- 円 / pt / 枚
  valid_from TEXT,                    -- YYYY-MM-DD
  expires_at TEXT,                    -- YYYY-MM-DD（当日末まで有効、無期限は NULL）
  code TEXT,                          -- 券番号・PIN・バーコード値
  code_format TEXT,                   -- 'QR' / 'CODE128' 等（任意）
  conditions TEXT,                    -- 利用条件・対象店舗
  memo TEXT,
  closed_at TEXT,                     -- 手動で利用終了にした日時
  close_reason TEXT CHECK (close_reason IN ('manually_used','abandoned') OR close_reason IS NULL),
                                      -- 残高がある状態で終了した理由。使用済みと放棄を区別
  deleted_at TEXT,                    -- 論理削除
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

CREATE TABLE voucher_images (
  id INTEGER PRIMARY KEY,
  voucher_id INTEGER REFERENCES vouchers(id),  -- NULL = 未確定（OCR 後の下書き）
  path TEXT NOT NULL,                 -- DATA_DIR からの相対パス
  role TEXT NOT NULL DEFAULT 'front' CHECK (role IN ('front','back','other')),
  sha256 TEXT NOT NULL,               -- 重複検知用
  ocr_json TEXT,                      -- OCR 結果（生 JSON）
  ocr_model TEXT,
  created_at TEXT NOT NULL
);

CREATE TABLE usage_logs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  voucher_id INTEGER NOT NULL REFERENCES vouchers(id),
  entry_type TEXT NOT NULL CHECK (entry_type IN ('use','cancel','adjust')),
  delta INTEGER NOT NULL,
  cancel_of INTEGER REFERENCES usage_logs(id),  -- 取消元の履歴
  CHECK ((entry_type = 'use' AND delta < 0 AND cancel_of IS NULL)
      OR (entry_type = 'cancel' AND delta > 0 AND cancel_of IS NOT NULL)
      OR (entry_type = 'adjust' AND delta <> 0 AND cancel_of IS NULL)),
  used_at TEXT NOT NULL,              -- 利用日（ISO8601）
  note TEXT,                          -- 利用店舗・メモ
  created_at TEXT NOT NULL
);

CREATE TABLE notification_log (        -- 送信先ごとの配信・再試行状態
  voucher_id INTEGER NOT NULL REFERENCES vouchers(id),
  destination_id TEXT NOT NULL,       -- config の送信先 ID（googlechat-main 等）
  days_before INTEGER NOT NULL,
  expires_at TEXT NOT NULL,           -- 期限変更時は別の通知キーになる
  status TEXT NOT NULL CHECK (status IN ('pending','sent','skipped','failed')),
  attempt_count INTEGER NOT NULL DEFAULT 0,
  next_attempt_at TEXT,
  sent_at TEXT,
  last_error TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (voucher_id, destination_id, days_before, expires_at)
);

CREATE INDEX idx_vouchers_expires ON vouchers(expires_at) WHERE deleted_at IS NULL;
CREATE INDEX idx_vouchers_category ON vouchers(category_id);
CREATE INDEX idx_usage_voucher ON usage_logs(voucher_id, used_at);
CREATE INDEX idx_images_voucher ON voucher_images(voucher_id);
CREATE INDEX idx_notification_retry ON notification_log(status, next_attempt_at);
CREATE UNIQUE INDEX idx_usage_cancel_once ON usage_logs(cancel_of) WHERE cancel_of IS NOT NULL;
```

スキーマのバージョンは `PRAGMA user_version` と埋め込み SQL で管理する。

### 5.2 不変条件と更新ルール

- `vouchers` 1行は「1回の付与・発行単位」を表す。同じ発行元・券種でも付与日や有効期限が異なる場合は別レコードにする。画面上のグルーピングは将来対応とする。各金額・ポイント・枚数は Go の `int64` で扱い、オーバーフローを検証する。
- `kind` と `unit` の意味を混同しない。`kind` は残高の性質（`ticket`／`points`／`amount`）、`unit` は残高単位（`枚`／`回`／`pt`／`円`）。割引率など券面上の特典内容は `title`／`conditions` に記録し、利用可能回数を `initial_amount` と `unit=回` で管理する。

- **残高検算**：`remaining_amount = initial_amount + SUM(usage_logs.delta)` を常に満たす。`remaining_amount` は参照高速化のためのキャッシュであり、履歴の追加と**同一トランザクション**で更新する。`webapp.exe check` で全券を検算できる。
- **利用（use）**：`delta < 0`。`remaining_amount + delta < 0` となる場合は拒否する。
- **取消（cancel）**：`delta > 0`、`cancel_of` に元の `use` 履歴を指定。元の利用額と同額だけを一度だけ取り消せる。部分取消は MVP では対象外とする。履歴行は更新・削除せず、訂正は新しい行で行う。
- **補正（adjust）**：誤入力の訂正用。メモを必須とし、残高が負にならないことを検証する。
- **削除**：券は `deleted_at` による論理削除。物理削除は行わない（履歴保護）。

### 5.3 ステータス（保存せず導出）

上から順に判定し、最初に該当したものを採用する。

| 順 | 状態 | 条件 |
| --- | --- | --- |
| 1 | 削除済み | `deleted_at` が非 NULL（通常一覧では非表示） |
| 2 | 利用終了 | `remaining_amount = 0` または `closed_at` が非 NULL（`close_reason` で使用済み／放棄を区別） |
| 3 | 利用開始前 | `valid_from` が今日（JST）より後 |
| 4 | 期限切れ | `expires_at` が今日（JST）より前 |
| 5 | 一部利用中 | `remaining_amount < initial_amount` |
| 6 | 利用可能 | 上記以外 |

「期限が近い」は状態ではなく、`expires_at` までの日数による表示バッジとして扱う（既定は30日以内）。期限切れの券は残高を保持したまま表示し、失効を履歴に書き込まない。

## 6. 機能要件

### 6.1 登録（写真・OCR 補助）

1. スマホで撮影または選択する（`<input type="file" accept="image/*" capture>`）。ブラウザ側で JPEG 変換と長辺リサイズ（約1600px）を行う。
2. サーバは画像を `uploads/tmp/` に保存し、SHA-256 を計算する。既存画像と同一なら「登録済みの可能性」を警告する（拒否はしない）。
3. OCR を非同期で実行し、画面は進捗表示のあと候補値をフォームに反映する。
4. ユーザーが全項目を確認・修正し、確定すると券と画像が保存される（画像は `images/` へ移動）。確定されなかった画像は24時間後に削除する。
5. OCR を使わず、写真なしでも登録できる。表面・裏面など複数枚の添付に対応する。
6. 券番号・PIN・金額・期限は、元画像を並べて表示した確認画面を必ず経由する。

### 6.2 利用・残高管理

- 利用登録は「利用量（または全額）・利用日・メモ」を入力する。登録と同時に残高が更新される。
- 例：10000pt を 3000／5000／2000 と3回に分けて利用 → 履歴3件、残高0、状態は自動的に「使用済み」。
- 枚数券は「1枚使う」をワンタップで登録できる。残高が0になれば使用済み。
- 残高が残っていても、手動で「使用済み／放棄にする」（`closed_at`）と、その解除ができる。
- 利用履歴の取消（6.2 の cancel）に対応する。

### 6.3 一覧・検索・並び替え

- 絞り込み：ステータス、ジャンル、期限が近いもの（N日以内）。
- 検索：発行元・名称・メモ・利用条件のキーワード（件数が数百規模のため `LIKE` で実装。必要になれば FTS5 trigram を検討）。
- 並び替え：期限順（既定）、登録日順、残高順、発行元順。
- 券ごとに利用履歴を時系列で表示する。全体の履歴一覧も参照できる。

### 6.4 画面

一覧（期限バッジ付き）／詳細（履歴、画像、残高）／登録・編集（OCR 補助つき）／利用登録／**店頭提示画面**（券番号・バーコード／QR を大きく表示、画面を明るく保つ）／設定（Webhook 送信テスト、通知日数、カテゴリ編集）。PWA としてホーム画面に追加できる。

## 7. OCR連携仕様（Ollama）

### 7.1 方針

- Go から `http://127.0.0.1:11434` の Ollama API を呼び出す。Python は使わない。
- OCR 部分は `OCRProvider` インターフェースで切り離す。実装は `ollama`（既定）と `openai_compat`（OpenVINO Model Server など、同一マシンの `127.0.0.1` で動く OpenAI 互換サーバ）の2種類とする。`base_url` はループバック以外を拒否し、外部 OCR／LLM API へ送信できないようにする。
- OCR が失敗・タイムアウトしても、手動入力で登録を続行できる。

### 7.2 処理フロー

1. **前処理（Go）**：EXIF の向きを補正し、長辺 1600px 以内に縮小、JPEG で再エンコードして EXIF を除去する。
2. **バーコード／QR 解析（Go）**：検出できれば `code` と `code_format` の候補とする（VLM の読み取りより優先）。
3. **VLM 呼び出し**：画像と JSON スキーマを Ollama に送る。
4. **結果検証（Go）**：7.5 の検証ルールを適用し、項目ごとに「要確認」フラグを付ける。
5. 候補値と元画像をフォームに返し、ユーザーが確認・修正して確定する。

### 7.3 Ollama リクエスト

`POST /api/chat`

```json
{
  "model": "<config: ocr.model>",
  "stream": false,
  "keep_alive": "5m",
  "options": { "temperature": 0 },
  "format": { "type": "object", "properties": { "...": "7.4 のスキーマ" } },
  "messages": [
    { "role": "user", "content": "<プロンプト>", "images": ["<base64 JPEG>"] }
  ]
}
```

プロンプト方針：「画像に書かれている内容だけを抽出する。書かれていない項目は null とする。推測や補完をしない。日付や金額は画像の表記どおりの文字列で返す」。

### 7.4 出力スキーマ

| フィールド | 型 | 説明 |
| --- | --- | --- |
| `issuer` | string\|null | 発行元（会社名） |
| `title` | string\|null | 券種名・内容 |
| `kind` | `ticket`\|`points`\|`amount`\|`unknown` | 種別の推定 |
| `amount_text` | string\|null | 額面・ポイント・枚数の原文（例：`10,000円`、`3枚`） |
| `valid_from_text` | string\|null | 利用開始日の原文 |
| `expires_text` | string\|null | 有効期限の原文（和暦・「まで」等を含む） |
| `code` | string\|null | 券番号・PIN（読めた場合） |
| `conditions` | string\|null | 利用条件・対象店舗 |
| `category_guess` | string\|null | `categories` に存在する名前から選ぶ |
| `raw_text` | string | 画像の全文書き起こし |

日付や金額の**正規化は VLM に任せず Go で行う**（和暦→西暦、`2027年3月31日まで`→`2027-03-31`、`10,000円`→`10000` と `円`）。

### 7.5 検証ルール

- 日付が解釈できない場合は「要確認」。過去の日付は警告を表示する。
- 金額は整数であること。0 以下や解釈不能は「要確認」。
- **VLM が読み取った券番号・PIN は常に「要確認」**とし、元画像と並べて表示する。バーコード由来の値には「バーコード読取」と表示する。
- `category_guess` が登録済みカテゴリにない場合は空にする。
- JSON が壊れていた場合は1回だけ再試行し、それでも失敗すれば手動入力へ切り替える。

### 7.6 運用パラメータ

- 同時実行は1件（キューで直列化）。タイムアウトは既定 120 秒。
- モデル名は `config.yaml` で指定する。候補は Qwen 系 VLM や Gemma 3 の小型モデルとし、15 章の実機検証で決定する。
- `raw_text` や券番号をログに出力しない。
- `raw_text` と OCR 結果には券番号・PIN 等が含まれる可能性がある。保存する `ocr_json` は必要な構造化項目に限定し、全文書き起こしは既定で永続化しない。開発時のデバッグ保存は明示的な設定でのみ許可し、ログには出さない。

## 8. 通知（Webhook）

### 8.1 方針

通知は **Webhook のみ**とし、メール通知は実装しない。アプリ内の一覧・期限バッジは通知とは別に常に表示する。

### 8.2 対応形式・送信先

`notify.destinations[]` に送信先を登録する。Google Chat と Slack の両方に対応し、同じサービスに複数の送信先を登録できる。各送信先は固有の `id` を持ち、送信結果・再試行を独立して管理する。

| type | 送信内容 |
| --- | --- |
| `googlechat` | `{"text": "本文"}`（Google Chat スペースの Incoming Webhook） |
| `slack` | `{"text": "本文"}`（Slack Incoming Webhook） |

Webhook は Incoming Webhook のみを対象とし、Slack Bot Token／Google Chat API OAuth は使用しない。送信先ごとに有効・無効を切り替えられる。

### 8.3 通知タイミング

- Go 内のスケジューラ（ゴルーチン）が、毎日 `notify.time`（既定 09:00 JST）に実行する。Windows タスクスケジューラは使わない。
- **対象**：論理削除されておらず、`closed_at` が NULL で、残高が 0 を超え、`expires_at` を持つ券。
- **通知日**：期限までの日数が `notify.days_before`（既定 30／7／3／1／0 日前）のいずれかに一致した日。
- 同じ日の対象は**1通にまとめて**送る。
- **二重送信の抑制**：`notification_log` の主キー（券・送信先・日数・期限）で管理する。期限を編集した場合は新しい期限をキーとして再通知する。各送信先の成功状態は独立する。
- **取りこぼしの補完**：起動時と実行時に、通知時刻を過ぎていて未送信の分を確認する。停止期間中に複数の閾値を跨いだ券は、未通知の閾値のうち**最も小さい1つだけ**通知し、それより大きい閾値は `skipped` として記録する（連続通知を避ける）。
- **失敗時**：HTTP タイムアウトを設け、1分・5分・30分を目安に最大3回自動再試行する。失敗した送信先だけを再試行し、他の送信先の成功を巻き戻さない。上限後は `failed` として記録し、画面に警告を表示する。手動再送も可能とする。
- **配送保証**：外部 Webhook とローカル DB の間に分散トランザクションはないため exactly-once は保証しない。送信成功後、送信結果を DB に記録する前にプロセスが停止した場合は重複送信の可能性がある。実装上は at-least-once とし、この可能性を README に明記する。
- **まとめ方**：1送信先につき、同じ実行日に対象となった券を1つのメッセージにまとめる。配信結果は含まれる各券・送信先の `notification_log` に同じ結果で記録する。

### 8.4 通知本文の例

```text
【優待券の期限が近づいています】3件
・あと7日（2027-01-20）○○外食 食事券 残3枚
・あと1日（2027-01-14）△△鉄道 乗車券 残5,000円
・本日まで ××ポイント 残2,000pt
https://vouchers.example.com/
```

**券番号・PIN・画像は通知に含めない**（Webhook の送信先は外部サービスのため）。

### 8.5 Webhook URL の管理・送信

- URL は送信先 ID ごとの環境変数で与える（例：`APP_WEBHOOK_GOOGLECHAT_MAIN_URL`、`APP_WEBHOOK_SLACK_MAIN_URL`）。`config.yaml` には ID・type・環境変数名のみを記載し、URL 本体は保存しない。
- URL を知っていれば誰でも投稿できるため秘密情報として扱う。ログ・エラー・画面に URL 全体を出さない。設定画面では送信先名・種類・有効状態・マスク済み URL のみ表示する。
- 設定画面から任意 URL を入力できる機能は設けない。送信先 URL は環境変数からのみ取得する。
- URL は HTTPS、ポート 443、userinfo なしを必須とし、Google Chat は `chat.googleapis.com`、Slack は `hooks.slack.com` のホストだけを許可する。
- HTTP リダイレクトは自動追従しない。接続・応答タイムアウトを設定し、2xx のみ成功と判定する。レスポンス本文やエラーは長さを制限して記録し、URL・トークン等を必ずマスクする。
- 送信先ごとに独立して送信し、一方の失敗で他方を中止しない。並行送信数には上限を設ける。
- 「テスト送信」は送信先を個別に選択でき、テスト通知であることを本文に明記する。テスト送信は期限通知の `notification_log` に含めない。

## 9. セキュリティ

外部公開するため、以下は**すべて必須要件**とする。

- **ネットワーク**：Go と Ollama は `127.0.0.1` のみで待ち受ける。Windows ファイアウォールで外部からの受信を許可しない。外部との接続は `cloudflared` だけが行う。
- **認証**：Cloudflare Access を必須とする。Go 側でも `Cf-Access-Jwt-Assertion` の署名を JWKS で検証し、許可アルゴリズム、`kid`、`aud`、`iss`、`exp`、`nbf` を確認する。鍵はキャッシュし、未知の `kid` の場合のみ再取得する。検証に失敗したら 401。必要に応じて `email` と `email_verified` も確認する。
- **開発用の認証無効化**：`auth.mode: none` は `127.0.0.1` かつ明示フラグがある場合のみ許可し、公開用設定では起動を拒否する。
- **アップロード**：サイズ上限 10MB、画素数上限（画像爆弾対策）、拡張子ではなく実データで形式判定（JPEG／PNG／WebP）、再エンコード、ファイル名は UUID、EXIF（位置情報）を除去。HEIC は iOS Safari での実機試験を必須とし、ブラウザ変換できない場合は JPEG での再撮影・選択を案内する（HEIC を無条件に受け入れない）。
- **画像の配信・PWA**：`uploads/` は静的配信しない。認証付きエンドポイント経由で返し、`Cache-Control: private, no-store` を付ける。Service Worker は静的アセットのみキャッシュし、API・券面画像・店頭提示画面・個人情報を含む HTML はキャッシュしない。
- **Web 対策**：状態を変更するリクエストは `Origin` を許可ホストと完全一致で検証し、カスタムヘッダ／CSRF トークンも使用する。CORS は原則無効。CSP、クリックジャッキング対策、出力エスケープ、SQL プレースホルダを必須とする。
- **秘密情報**：Webhook URL や Tunnel トークンは Windows の保護されたサービス環境／資格情報ストア等で管理する。ログに券番号・PIN・Webhook URL・JWT を出さない。SQLite・画像・バックアップの保存先 ACL をサービスアカウントと管理者に限定する。OS とバックアップ先の BitLocker 等による暗号化を推奨する。
- **レート制限**：OCR エンドポイントは同時1件、かつ1分あたりの回数を制限する。

## 10. 運用・非機能要件

- **SQLite**：`journal_mode=WAL`、`busy_timeout=5000`、`foreign_keys=ON`（接続ごと）、`synchronous=NORMAL`。更新はすべてトランザクションで行い、書き込み用の接続は1本にする。
- **バックアップ**：毎日 `backup.time`（既定 03:00）に SQLite Backup API または `VACUUM INTO` で一貫性のある DB スナップショットを作成する。画像は DB スナップショットと対応するバックアップセットとして保存し、参照画像の欠落・ハッシュ不一致を検証する。直近 14 世代を保持し、`backup.copy_to` で別ディスク／NAS にも複製する。WAL モードの稼働中 DB ファイル単体はコピーしない。復元手順を文書化し、リリース前および定期的に復元テストを行う。
- **ログ**：`logs/` に JSON Lines 形式で出力し、日次ローテーション、30 日保持。
- **時刻**：JST 固定。Windows 上で `time.LoadLocation` が失敗しないよう `import _ "time/tzdata"` を入れる。日付は `YYYY-MM-DD`、日時は `+09:00` 付きの RFC3339 で保存する。
- **サービス化**：webapp は専用の低権限アカウント、updater は LocalSystem の Windows Service とする。Ollama／cloudflared もログオン不要で起動するサービスまたは起動時タスクとして構成し、自動起動・異常終了時の再起動を設定する。起動順は Ollama → webapp → cloudflared（依存関係を設定）。Windows Update による再起動後の自動復帰を確認する。
- **リソース**：iGPU はメインメモリを共有するため、OCR は同時1件、`keep_alive` は5分程度にして使用後にモデルを解放する。
- **ヘルスチェック**：`GET /healthz` は liveness（プロセス・DB の基本動作）を返し、Ollama は含めない。`GET /readyz` は DB・Ollama 等の依存状態を返す。OCR は任意機能のため Ollama 停止だけで `/healthz` を失敗させない。ローカル監視では両方とも認証なしで応答するが、Cloudflare Access はホスト全体に適用し、トンネル経由で `/healthz` を含む全パスを保護する。

## 11. セットアップ・デプロイ

### 11.1 `webapp.exe` のサブコマンド

| コマンド | 内容 |
| --- | --- |
| `serve`（既定） | サーバを起動する |
| `install` / `uninstall` | webapp Windows サービスの登録・解除（`kardianos/service`） |
| `updater.exe install` / `uninstall` | updater Windows サービスの登録・解除（管理者権限） |
| `check` | 設定、DB 整合性（残高の検算）、Ollama 疎通とモデル存在、ディレクトリ権限を検査して報告する |
| `backup` | DB バックアップを即時実行する |
| `version` | バージョン表示 |

上記に加え、`update`（最新版の確認と適用。別名 `upgrade`）と `update --check`（確認のみ）を提供する。詳細は 16 章。

### 11.2 `scripts/setup.ps1`（Windows 用、本番運用の対象）

管理者権限で実行する。**何度実行しても安全（冪等）**で、既存の DB・設定・画像には触れない。`-WhatIf` で実行内容だけを確認できる。ログは DATA_DIR の `logs/` に保存し、秘密情報を記録しない。INSTALL_DIR と DATA_DIR を作成し、サービス実行アカウントには DATA_DIR のみ必要な変更権限を付与する。

サポートする操作：

- `scripts/setup.ps1`：新規導入または既存環境の修復・更新。既存データは保持する。
- `scripts/setup.ps1 -Uninstall`：アプリが登録した webapp／updater サービス、アプリ専用タスク、アプリ専用のファイアウォール規則等を解除し、アプリの実行ファイルを削除する。**データは既定で保持**する。
- `scripts/setup.ps1 -Uninstall -PurgeData`：上記に加え、確認プロンプトの後に DATA_DIR（DB・画像・設定・バックアップ・ログ）を削除する。`-WhatIf` で削除対象を事前確認できる。
- `-KeepData` はアンインストール時の既定動作を明示するための指定とし、`-PurgeData` と同時指定できない。

アンインストール時の原則：

- webapp／updater のサービス停止・登録解除を行い、関連するアプリ専用の自動起動タスクも解除する。
- Ollama、取得済み Ollama モデル、cloudflared、Cloudflare Tunnel 自体は共有利用の可能性があるため**自動削除・解除しない**。セットアップ時に本アプリが作成した専用設定やサービスがある場合も、所有者を識別できるものだけを解除し、既存設定を上書き・削除しない。
- `-PurgeData` は DATA_DIR 全体を対象とする破壊的操作であり、アプリのサービス停止後に実行する。INSTALL_DIR と DATA_DIR が既定パスまたは明示的に確認されたパスであることを検証し、ルートやユーザープロファイル等を誤削除しない。
- 途中で失敗した場合は処理済み／未処理の項目を表示し、再実行で安全に続行できるようにする。

通常のインストール手順：

1. 管理者権限・OS バージョンを確認する。
2. Ollama が未導入なら導入する（`winget`、失敗時は公式インストーラのサイレント実行にフォールバック）。導入済みならスキップする。
3. 環境変数をマシン単位で設定する（11.3 を参照）。
4. Ollama を常駐化する。標準のログオン時自動起動ではなく、ログイン不要で起動するようサービスまたはタスクスケジューラ（起動時）に登録し、異常終了時の再起動を設定する。
5. 使用するモデルを取得する（`ollama pull <config の ocr.model>`）。数 GB のため進捗を表示する。
6. DATA_DIR に `config.yaml`（未作成時のみ）、`uploads/`、`backups/`、`logs/`、`update/` を用意する。
7. `webapp.exe install` で webapp を専用の低権限サービスアカウントとしてサービス登録する。`updater.exe install` で updater を LocalSystem サービスとして登録し、webapp サービスアカウントからの限定された名前付きパイプ要求だけを受け付ける ACL を設定する。`cloudflared` が導入済みであれば、トンネルのサービス登録も案内する（トークンは対話入力。ログに残さない）。
8. `webapp.exe check` を実行して疎通を確認し、結果を表示する。

### 11.3 環境変数

| 変数 | 用途 |
| --- | --- |
| `OLLAMA_HOST` | `127.0.0.1:11434` に固定 |
| `OLLAMA_VULKAN` | `1`（Intel GPU を Vulkan で利用。実機検証で効果を確認） |
| `OLLAMA_KEEP_ALIVE` | `5m` |
| `OLLAMA_NUM_PARALLEL` | `1` |
| `OLLAMA_MODELS` | モデル保存先（容量のあるドライブ） |
| `APP_WEBHOOK_GOOGLECHAT_MAIN_URL` | Google Chat の送信先 `googlechat-main` の URL（秘密情報） |
| `APP_WEBHOOK_SLACK_MAIN_URL` | Slack の送信先 `slack-main` の URL（秘密情報） |

送信先を追加する場合は、送信先 ID に対応する環境変数を追加する。環境変数名は `config.yaml` の `env` 参照と一致させる。

### 11.4 Linux／macOS（`setup.sh`）

運用先は Windows のため優先度は低く、Windows 版が安定してから作成する。Linux は systemd、macOS は launchd で常駐化する。

将来の `scripts/setup.sh` は `scripts/setup.ps1` と同じライフサイクル操作を提供する：

- `./scripts/setup.sh`：インストール／修復（冪等）。
- `./scripts/setup.sh --uninstall`：アプリ専用の systemd unit または launchd plist、関連タスク、実行ファイルを解除・削除し、データは保持する。
- `./scripts/setup.sh --uninstall --purge-data`：確認後に DATA_DIR を削除する。
- `--keep-data` はアンインストール時の既定動作を明示する指定とし、`--purge-data` と同時指定できない。

Ollama や cloudflared など共有利用される依存ソフトは自動削除しない。Linux／macOS 版のサービス名・権限・データディレクトリは各 OS の標準に従い、Windows 版と同じくアプリが所有するリソースだけを解除する。`--dry-run` 相当の確認機能を用意し、実装時に OS ごとの安全な削除対象をテストする。

### 11.5 アップデート手順

通常の更新は 16 章の updater を使用する。自動適用・手動適用とも同じ検証手順を通す。手動復旧時は、サービス停止 → 旧版／新版の exe 配置 → サービス開始の順で行う。DB マイグレーション前に必ずバックアップを取得する。

## 12. 設定ファイル（`config.yaml` の既定値）

```yaml
server:
  listen: "127.0.0.1:8080"
  public_url: "https://vouchers.example.com"   # 通知本文のリンクに使用
  static_dir: ""            # 空なら go:embed を使用（開発時のみ指定）
auth:
  mode: cf_access           # cf_access | none（開発専用）
  team_domain: "yourteam.cloudflareaccess.com"
  audience: ""              # Access アプリケーションの AUD タグ
  allowed_emails: []        # 空なら Access の判定のみ
ocr:
  provider: ollama          # ollama | openai_compat
  base_url: "http://127.0.0.1:11434"
  model: ""                 # 15 章の検証後に確定
  timeout_sec: 120
  max_image_px: 1600
  keep_alive: "5m"
upload:
  max_bytes: 10485760
  tmp_ttl_hours: 24
notify:
  enabled: true
  time: "09:00"
  days_before: [30, 7, 3, 1, 0]
  request_timeout_sec: 10
  retry_delays_sec: [60, 300, 1800]
  destinations:             # URL 本体は env から取得（8.5）
    - id: googlechat-main
      type: googlechat
      env: APP_WEBHOOK_GOOGLECHAT_MAIN_URL
      enabled: true
    - id: slack-main
      type: slack
      env: APP_WEBHOOK_SLACK_MAIN_URL
      enabled: true
update:                     # 配布元リポジトリはビルド時に埋め込む（実行時は変更不可）
  check_enabled: true
  check_interval_hours: 24
  channel: stable           # stable | prerelease
  auto_apply: true          # Stable版を毎晩自動適用（設定画面／configで無効化可能）
  apply_time: "03:30"       # JST。毎日03:00のバックアップ完了後
  apply_channel: stable     # 自動適用は stable のみ。prerelease は手動適用のみ
  catch_up_hours: 12        # 予定時刻に停止中なら、起動後12時間以内に1回だけ補完
  notify_result: true       # 更新結果をWebhookで通知（券情報・秘密情報は含めない）
  health_timeout_sec: 60
backup:
  enabled: true
  time: "03:00"
  keep: 14
  copy_to: ""               # 別ディスク／NAS のパス（任意）
timezone: "Asia/Tokyo"
```

## 13. API 概要

| メソッド・パス | 内容 |
| --- | --- |
| `GET /api/vouchers` | 一覧（`status`、`category`、`q`、`sort`、`expiring_within`） |
| `POST /api/vouchers` | 券の新規登録 |
| `GET・PUT・DELETE /api/vouchers/{id}` | 詳細・更新・論理削除 |
| `POST /api/vouchers/{id}/usage` | 利用登録（`use`／`adjust`） |
| `POST /api/usage/{id}/cancel` | 利用の取消 |
| `POST /api/vouchers/{id}/close`・`reopen` | 手動で使用済み・放棄にする／解除 |
| `POST /api/uploads` | 画像を `tmp` に保存（重複判定を返す） |
| `POST /api/uploads/{id}/ocr`、`GET /api/ocr/{job_id}` | OCR の開始と結果取得 |
| `GET /api/images/{id}` | 画像の配信（認証必須） |
| `GET・POST /api/categories` | ジャンルの取得・編集 |
| `POST /api/notify/test` | 指定した Webhook 送信先へのテスト送信 |
| `POST /api/notify/retry` | 失敗した通知の手動再送（送信先を指定） |
| `GET /healthz` | liveness（ローカルのみ、Ollama の状態に依存しない） |
| `GET /readyz` | readiness（DB・Ollama 等の依存状態、ローカルのみ） |
| `GET /api/notify/destinations` | Webhook 送信先の種類・有効状態（URL は返さない） |

セルフアップデート用の API（認証必須。状態を変更するものは CSRF 対策の対象）：

| メソッド・パス | 内容 |
| --- | --- |
| `GET /api/update/status` | 現在の版、最新版、更新の可否、直近の更新結果 |
| `POST /api/update/check` | 今すぐ最新版を確認する |
| `POST /api/update/apply` | 更新を適用して再起動する（確認ダイアログ必須） |

## 14. 受け入れ基準

1. スマホで撮影してから、OCR の結果を確認して保存するまでを **1分以内**（OCR 待ちを含む）で行える。
2. 10000pt を 3000／5000／2000 の3回に分けて利用し、履歴3件、残高0、状態「使用済み」になる。途中の各時点で残高が正しい。
3. 残高を超える利用は拒否される。利用の取消で残高が戻り、取消の二重実行はできない。
4. `webapp.exe check` で、全券について `initial_amount + SUM(delta) = remaining_amount` が成り立つ。
5. 期限の 30／7／3／1／0 日前に、設定済みの各 Webhook 送信先へ通知される。送信先ごとに成功・失敗・再試行状態が記録され、片方の失敗が他方に影響しない。通常運用で重複を抑止する（クラッシュ時の重複可能性は仕様に明記）。期限を変更すると新しい期限に対して再通知される。
6. 通知本文に券番号・PIN・画像が含まれない。
7. Ollama を停止した状態でも、手動入力による登録・利用登録・検索ができる。
8. Cloudflare Access を通さないアクセス、および署名・iss・aud・exp 等が不正な JWT は 401 になる。CSRF・Origin 検証が機能し、`uploads/` に URL で直接アクセスできない。PWA のキャッシュに券面画像や API 応答が残らない。
9. NUC を再起動すると、人手の操作なしで Ollama・webapp・cloudflared が復帰する。Ollama が停止していても `/healthz` はアプリの稼働状態を正しく返し、`/readyz` は OCR 利用不可を示す。
10. バックアップから別フォルダへ復元し、一覧・履歴・画像が欠けずに表示できる。

**セルフアップデート・リリース・通知（16・17 章、8 章）**

- 更新確認で最新版の有無が表示され、更新ボタンを押すと、DB バックアップ→置換→再起動→ヘルスチェックまで人手なしで完了する。
- チェックサムまたは署名が不正な成果物は適用されず、稼働中の版は変わらない。
- 新版が起動に失敗した場合、旧版と更新前の DB に自動で戻り、サービスが復旧する。
- 更新の前後で `app_data.db`、`uploads/`、`config.yaml` の内容が保たれる。
- macOS の `make verify` と NUC の Windows `scripts/verify.ps1` が全件合格してからタグを打つ。タグ push により GitHub Actions が再検証・成果物作成・署名・公開を行う。
- Google Chat と Slack の両方にテスト送信が届き、片方が失敗してももう片方は送信される。送信先ごとの成功・失敗・再試行状態が確認できる。
- 画面・通知・エラーメッセージがすべて日本語で表示される。

## 15. 実機検証計画・未決事項

### 15.1 実機検証（モデル選定の前に実施）

1. NUC に Ollama を導入し、`OLLAMA_VULKAN=1` で iGPU が使われるか確認する（`ollama ps` で GPU／CPU の割り当てを見る）。
2. 実際の優待券写真を 5〜10 枚用意する（斜め撮影、暗所、光沢、裏面を含める）。
3. 候補モデル 2〜3 種で、7.4 のスキーマに従って抽出させる。
4. 1枚あたりの所要時間と、項目別（発行元・期限・額面・券番号）の正答率を記録する。
5. 速度や精度が足りない場合のみ、OpenVINO Model Server（iGPU／NPU）への切り替えを検討する。`openai_compat` プロバイダで差し替えられる設計とする。

### 15.2 未決事項

| 項目 | 状態 |
| --- | --- |
| 使用する VLM モデル名 | 15.1 の検証後に確定 |
| Webhook の送信先 | Google Chat と Slack に決定。Webhook URL は未取得 |
| 公開ホスト名、Cloudflare Access の許可方法 | 未定 |
| バックアップの複製先（別ディスク／NAS） | 未定 |
| 通知時刻・通知する日数 | 既定値（09:00、30／7／3／1／0 日前）で開始し、使いながら調整 |
| GitHub リポジトリ名と公開範囲（public／private） | 未定。private の場合は更新取得にトークンが必要（16.6） |
| 更新成果物の署名方式 | Ed25519／minisign を必須採用。公開鍵の固定と秘密鍵の保管・承認フローを実装時に確定 |
| 割引率・定額割引・無料引換などの表現 | MVP は `title`／`conditions` と `unit=回` で表現する想定。より細かな特典種別が必要か確認 |
| 同一優待の複数回付与の一覧表示 | DB は付与単位で別レコード。画面でまとめて表示するかは未決 |
| 券番号・PIN の暗号化 | OS／バックアップの BitLocker と ACL を前提。アプリ内暗号化も必要か確認 |
| 更新の適用方法 | Stable版の夜間自動適用を既定で有効（毎日03:30 JST）。設定画面／configで無効化可能。prerelease は手動のみ |
| PWA のオフライン閲覧（券番号の店頭提示用） | 今回は対象外。セキュリティとの兼ね合いで将来検討 |

### 15.3 実装マイルストーン

- **M1**：DB・マイグレーション、券と利用履歴の CRUD、残高の整合性、`check`。
- **M2**：Web UI（一覧・詳細・登録・利用登録・店頭提示画面）、PWA 化、検索。
- **M3**：画像アップロード、前処理、Ollama による OCR、バーコード読み取り、確認画面。
- **M4**：Webhook 通知とスケジューラ、バックアップ。
- **M5**：認証（Access JWT 検証）、サービス化、`setup.ps1`（新規導入・冪等な再実行・アンインストール／データ保持・明示的なデータ削除）、受け入れ基準の確認。

- **M6**：セルフアップデート（updater による停止・検証・置換・再起動・ロールバック、Stable版の夜間自動適用）、`make verify`／`verify.ps1`、GitHub Actions の CI・リリースワークフロー、Google Chat／Slack の送信先別管理。

## 16. セルフアップデート

### 16.1 方針

- GitHub Releases の最新版を取得し、updater サービスが `webapp.exe` を置換して再起動する。操作は**夜間自動適用**、**画面の「今すぐ更新して再起動」ボタン**、**CLI（`webapp.exe update`）**の3通り。
- Stable版の夜間自動適用を既定で有効にする。既定時刻は毎日 **03:30 JST**（バックアップ既定時刻03:00の後）。設定画面または `update.auto_apply: false` で無効化できる。自動適用の対象は Stable のみとし、prerelease は手動適用に限定する。
- 起動5分後とその後24時間ごとに最新版を確認し、新しい版があれば画面のバッジで知らせる。自動適用が有効な場合は、次の適用時刻に所定の安全確認を通過した版だけを適用する。
- どんな失敗でも、稼働中の版、`app_data.db`、`uploads/`、`config.yaml` を壊さないことを最優先にする。
- 更新は必ず署名検証を行い、別プロセスの updater サービスが停止・置換・再起動・ロールバックを担当する。Web アプリ本体が自分自身の実行ファイルを置換する実装は禁止する。

### 16.2 リリース成果物

- タグは `vMAJOR.MINOR.PATCH`（例：`v0.3.1`）。`-rc1` などが付くものは prerelease として扱う。
- 版はビルド時に `-ldflags "-X main.version=<tag> -X main.commit=<sha>"` で埋め込み、`webapp.exe version` と画面のフッターに表示する。
- 成果物は OS・CPU 別の ZIP とし、**SHA-256 の `checksums.txt`** を必ず添える（`webapp` はアプリ名の仮称）。

| ファイル | 内容 |
| --- | --- |
| `webapp-win-x64.zip` | `webapp.exe`、`updater.exe`、README（運用機用。必須） |
| `webapp-mac-arm64.zip` | 開発機（macOS）用 |
| `webapp-linux-x64.zip` | 将来の Linux 運用用 |
| `checksums.txt` | 上記 ZIP の SHA-256 |
| `checksums.txt.sig` | Ed25519／minisign 署名（必須） |

### 16.3 更新の確認

- `channel: stable` は `GET /repos/<owner>/<repo>/releases/latest` を使う。`channel: prerelease` は `GET /repos/<owner>/<repo>/releases?per_page=100` から draft を除外し、prerelease を含めて SemVer で最新のものを選ぶ。GitHub API の応答を必ず検証し、タグ名・アセット名・OS／CPU を照合する。
- 確認のタイミングは、起動5分後、その後24時間ごと（数時間のランダムな揺らぎを加える）、画面の「今すぐ確認」ボタン。ETag を使い、変化がなければ転送を省く。
- 自動適用スケジュールは `update.apply_time`（既定03:30 JST）。時刻判定は `Asia/Tokyo` で行い、Windows のスリープ・停止中に時刻を過ぎた場合は、次回起動後 `update.catch_up_hours`（既定12時間）以内に1回だけ実行する。期限を過ぎた場合はその日の自動適用を見送り、次の定時まで待つ。
- 自動適用は `channel=stable` かつ `apply_channel=stable` の場合のみ行う。同一バージョンの再適用、prerelease、ダウングレードは行わない。
- 現在の版より新しい semver がある場合だけ「更新あり」とする。古い版へのダウングレードは通常操作では行わない。

### 16.4 夜間自動適用スケジューラ

- スケジューラは updater サービス側に実装し、webapp の停止中も更新処理を開始・復旧できるようにする。更新前のバックアップ・アプリ固有の事前検査は webapp の保守用 CLI／IPC を利用し、実行ファイルの停止・置換・再起動は updater が担当する。Windows タスクスケジューラに別の更新タスクを重複登録しない。
- 毎日 `update.apply_time`（既定03:30 JST）に、Stable版の更新確認結果を再取得して適用対象を確定する。GitHub Releases の draft／prerelease、署名不正、同一・旧バージョンは対象外。
- 直近のバックアップが当日の `backup.time`（既定03:00 JST）以降に正常完了していること、DB・画像のバックアップセットが検証済みであることを必須とする。バックアップ失敗・別ディスクへの必須コピー失敗・ディスク空き容量不足の場合は更新せず、次回に再試行する。
- OCR 処理や書き込みトランザクションが実行中の場合は終了を待つ。待機上限を超えた場合はその日の自動適用を見送り、アプリを停止させない。
- 更新処理は 16.5 の手順と同じ署名検証、selftest、事前バックアップ、updater による停止・置換・再起動・ヘルスチェック・ロールバックを必ず通す。自動更新だからといって検証を省略しない。
- 予定時刻に PC が停止・スリープ中だった場合は、起動後 `update.catch_up_hours`（既定12時間）以内に限り1回だけ補完実行する。期限を過ぎていれば当日は見送り、次の定時実行を待つ。更新中に Windows の自動再起動やスリープへ移行しないよう、可能な範囲で実行中の電源状態を保護する。
- 更新成功・更新なし・見送り・失敗・ロールバックを監査ログに記録する。`update.notify_result`（既定 true）でWebhook通知を制御し、券情報・秘密情報・更新用トークンは含めず、バージョン・結果・理由・時刻だけを送る。通知失敗は更新結果に影響させない。
- 設定画面に自動更新の有効／無効、適用時刻、更新チャンネル、最終実行結果を表示する。自動適用を無効にしても、更新確認とバッジ表示は継続する。

### 16.5 更新手順（`apply`）

1. **排他・メンテナンス**：更新ロックを取得し二重実行を防ぐ。更新中は書き込み系 API を 503 にし、更新完了またはロールバック確定まで書き込みを再開しない。
2. **ダウンロード**：ZIP、`checksums.txt`、署名を DATA_DIR の一時ディレクトリへ取得する。途中失敗時は現行環境に影響しない。
3. **検証**：SHA-256 と Ed25519／minisign 署名を必須検証する。不一致なら中止する。
4. **事前試験**：展開した新版を `selftest` で実行する。設定形式、埋め込み静的ファイル、アーキテクチャ、一時 DB でのマイグレーションを確認する。
5. **事前バックアップ**：DB と画像の整合性が取れたバックアップセットを作成し、旧バイナリも退避する。
6. **updater への依頼**：Web アプリ本体は更新計画を DATA_DIR に書き、名前付きパイプで updater サービスに更新を依頼して終了する。updater はダウンロード済み成果物の署名・チェックサムを再検証し、Windows Service を停止してから exe を置換する。本体プロセス自身は自分の exe を置換しない。
7. **再起動・検証**：updater がサービスを起動し、`/healthz` が `health_timeout_sec`（既定60秒）以内に正常になることを確認する。新版はマイグレーション後もメンテナンス状態を維持し、updater の確定通知を受けるまで書き込みを受け付けない。
8. **確定またはロールバック**：検証成功後に updater が更新を確定し、メンテナンス状態を解除する。失敗時はサービス停止→旧 exe と更新前 DB の復元→サービス再起動を updater が実施する。新版が起動できない場合でも updater が復旧できる構成にする。

ロールバックの補足：

- 更新中は書き込みを再開しないため、ロールバックによるユーザーデータ消失を発生させない。更新確定後は自動ロールバックを行わず、障害時は別途バックアップ復元を伴う手動復旧とする。
- updater は本体と独立した LocalSystem サービスとして動作するため、新版が起動できない場合も旧版へ戻せる。更新要求は固定された IPC メッセージと署名済み成果物に限定し、任意コマンド実行機能を持たせない。最終手段として updater を使わない手動復旧手順を README に載せる。
- DB 復元時はサービスを停止し、SQLite Backup API 等で整合性のある DB を復元する。稼働中 DB の `-wal`／`-shm` を単純削除して差し替える手順は禁止する。

### 16.6 セキュリティ

- **更新元は固定**：リポジトリ（`owner/repo`）はビルド時に埋め込み、設定ファイルや画面からは変更できない。HTTPS のみ許可し、ダウンロード先は GitHub API と GitHub Releases の既知の配布ドメインに限定する。リダイレクト先も毎回検証し、任意ホストへの転送を許可しない。
- **チェックサム検証は必須**。ただし `checksums.txt` と ZIP が同じ場所にあるため、GitHub のアカウントやリポジトリが侵害された場合は防げない。
- **署名検証（Ed25519／minisign）を必須**とする。公開鍵をバイナリに埋め込み、署名対象の checksums ファイルを検証する。署名秘密鍵は GitHub Actions の保護された Environment Secret に置き、リリース環境の承認・タグ保護を有効にする。チェックサム単独では GitHub 側の侵害に対抗できない。
- **private リポジトリの場合**：Releases の取得にトークンが必要。対象リポジトリ1つ・Contents の読み取りのみの fine-grained トークンを、環境変数 `VOUCHER_UPDATE_TOKEN` で渡す。public ならトークンは不要。
- 更新の実行は、認証済みの画面操作または CLI のみ。CSRF 対策を適用し、操作を `logs/` に記録する。

### 16.7 実装メモ

- 置換処理は自作せず、実績のあるライブラリを使う。候補は `creativeprojects/go-selfupdate`（GitHub Releases に対応。チェックサム・署名検証あり）と `minio/selfupdate`（置換とロールバックのみ）。Windows 上での置換と再起動を試してから決める。
- ライブラリにない部分（事前試験、DB バックアップ、`pending` の状態管理、サービスの再起動）は自前で実装する。
- updater はサービス停止・置換・再起動・ヘルスチェック・ロールバックを担う独立した小さな実行ファイルとする。更新中に updater 自身を更新しない。updater の更新は通常アプリとは別の手動手順とする。Windows Defender による隔離・SmartScreen の挙動を実機で確認する。

## 17. テストとリリース手順

このプロジェクトは運用先が Windows ネイティブであるため、macOS 上のクロスビルドだけでは Windows のサービス・ファイルロック・パス・権限・updater の正しさを証明できない。Windows ネイティブのテストを必須とする。

### 17.1 方針

- **ローカルで全テストに合格してから PR／リリースタグを push する**。通常の push／PR では CI を実行し、リリースタグでは CI を再実行したうえで成果物を作成する。
- ローカルの入口は `make verify`（macOS／Linux）と `scripts/verify.ps1`（Windows）とする。両者は同じ Go テスト・静的検査を実行し、OS 固有テストは各 OS で追加実行する。CI も Windows と Ubuntu でそれぞれ対応する検証スクリプトを実行する。
- 時刻、HTTP、ファイルシステム、Ollama、Webhook、GitHub は差し替え可能な部品（インターフェース）にし、テストでは本物を使わない。

### 17.2 ローカルテスト（`make verify`）

1つでも失敗したら、タグを打たない。

| # | 段階 | 内容 |
| --- | --- | --- |
| 1 | 静的検査 | `gofmt` の差分なし、`go vet`、`staticcheck`、`govulncheck`（依存の既知の脆弱性） |
| 2 | 単体テスト | 残高計算とステータス導出、日付・金額の正規化（和暦を含む）、通知の対象判定・二重送信防止・取りこぼし補完（時刻を注入）、JWT 検証、アップロード検証、Webhook 本文の整形 |
| 3 | DB テスト | 空の DB から最新まで、および各旧版から最新へのマイグレーション、外部キー、`check` による残高の検算、同時書き込み（WAL・busy\_timeout） |
| 4 | API 結合テスト | `httptest` で全エンドポイントを検証。認証あり／なし／期限切れ JWT、CSRF、入力の境界値 |
| 5 | 外部連携のモック | Ollama（正常・壊れた JSON・タイムアウト・モデル未導入）、Google Chat／Slack（成功・4xx・5xx・片方だけ失敗） |
| 6 | セルフアップデート試験 | ローカルに偽の Releases サーバを立て、下記のケースを自動実行 |
| 7 | クロスビルド | `windows/amd64`、`darwin/arm64`、`linux/amd64` を `CGO_ENABLED=0` でビルドし、`version` の実行と静的ファイルの埋め込みを確認 |
| 8 | E2E スモーク | 一時ディレクトリで実バイナリを起動 → `/healthz` → 券の登録 → 分割利用 → 残高確認 → 通知（モック）→ バックアップ → 停止。起動時の初期化が既存データを上書きしないことも確認 |
| 9 | 競合検査 | `go test -race ./...`（race detector 用に CGO と C コンパイラが必要。macOS／Linux の CI で実行し、配布バイナリは引き続き `CGO_ENABLED=0`） |
| 10 | 秘密情報検査 | `gitleaks` で Webhook URL、トークン、鍵、券番号がリポジトリに混入していないことを確認 |

**セルフアップデート試験のケース（段階6）**

- 正常な更新（旧版→新版）。DB・設定・画像が保たれる。
- チェックサム不一致、署名不正、ZIP の破損。
- ダウンロードの中断とタイムアウト。
- 許可外のホストへの誘導（リダイレクトを含む）。
- 事前試験（`selftest`）の失敗。
- 新版が起動しない、またはヘルスチェックに失敗 → 旧版と更新前 DB への自動ロールバック。
- 更新の二重実行、更新中の API 呼び出し（503）。
- 同じ版、古い版、prerelease が更新対象にならないこと。
- 夜間自動適用の有効／無効、指定時刻、バックアップ未完了時の見送り、起動後の補完期限、更新処理中の多重起動防止。
- アンインストールでアプリ所有のサービスだけが解除され、Ollama／cloudflared 等の共有依存とデータが既定では残ること。`-PurgeData` の場合だけ DATA_DIR が削除されること。

テストに使うデータは合成したものだけとし、実際の券面写真、本物の Webhook URL、本物の券番号はリポジトリに入れない（`.gitignore` で除外）。

### 17.3 手動確認（リリース前チェックリスト）

自動化できない実機・外部サービス依存の確認として、機能変更を含むリリース前に実施する。

- NUC 上で、現行版から新版へ更新し、サービス停止・置換・再起動・ヘルスチェックを確認する。
- 新版を起動不能にするテスト成果物で更新を失敗させ、updater が旧版へ戻せることを確認する。
- 実際の優待券写真 5〜10 枚で OCR を確認する（`-tags ocr_live`。画像は Git に含めない）。発行元・期限・金額／ポイント・券番号の項目別正答率と処理時間を記録する。
- Google Chat と Slack の実際の Webhook に個別テスト送信し、両方の到達を確認する。片方を意図的に無効化し、他方の通知が成功することも確認する。
- クリーンな Windows Sandbox または VM で `setup.ps1` の新規導入・再実行・`-WhatIf`・`-Uninstall`（データ保持）・`-Uninstall -PurgeData`（確認後のデータ削除）・復旧を確認する。Ollama／cloudflared が削除されないことも確認する。
- 夜間自動更新について、03:30 JST の定時実行、バックアップ未完了時の見送り、スリープ／停止後の12時間以内の補完、Stable以外を適用しないこと、更新失敗時のロールバック、Webhook通知失敗が更新に影響しないことをテストする。
- スマートフォン実機（iOS Safari／Android Chrome）で撮影・HEIC/JPEG変換・アップロード・PWA追加・店頭提示画面・画面輝度・通信回線切替を確認する。
- Cloudflare Access を経由した外部接続と、許可されていないアカウント／直接アクセスの拒否を確認する。
- バックアップから DB と画像を別フォルダへ復元し、画像リンク・履歴・残高が一致することを確認する。

### 17.4 GitHub Actions

- `ci.yml`（push・PR）：Ubuntu と Windows の両方で実行する。Ubuntu は `make verify` と `go test -race ./...`、Windows は `scripts/verify.ps1` と Windows 固有テストを実行する。Windows では `setup.ps1` の PSScriptAnalyzer／Pester 検査も行う。
- ビルド検証：`windows/amd64`、`darwin/arm64`、`linux/amd64` を `CGO_ENABLED=0` でビルドする。Windows ランナーでは Windows バイナリを実行し `version`、`selftest`、一時 DATA_DIR での起動・API スモークを確認する。
- `release.yml`（`v*` タグ）：CI と同じ検証を再実行 → クロスビルド → `webapp-win-x64.zip`（`webapp.exe` と `updater.exe`、README、初期 config）等を作成 → SHA-256 と署名を生成 → **ドラフト** GitHub Release を作成 → Windows ランナーで配布 ZIP を展開し、実バイナリの起動・API スモーク・更新テストを実行 → 合格した場合だけ公開する。`-rcN` 付きは prerelease とする。
- Release の公開前に全検証が完了していること。公開後に自宅 NUC が更新を検知するため、ドラフトの段階で成果物と署名を検証する。
- ワークフローの権限は必要最小限とし、Release 作成ジョブのみ `contents: write` を付与する。第三者 Action は完全な commit SHA で固定する。署名鍵は保護された GitHub Environment Secret に置き、タグ／Environment の保護ルールを設定する。PR から秘密情報を参照できるワークフロー構成にしない。

### 17.5 リリースの流れ

1. 開発機（macOS）で `make verify` が全件合格する。
2. NUC（Windows ネイティブ）で `scripts/verify.ps1` と Windows 固有テストが全件合格する。
3. 17.3 の実機チェックリストを実施する（機能変更を含む版）。
4. `CHANGELOG` を更新し、PR をマージする。CI が成功したコミットに `vX.Y.Z` タグを付けて push する。
5. Actions が検証・ビルド・署名を行い、ドラフト Release を作成する。Windows ランナーの配布物スモークに合格した場合だけ公開する。
6. 自宅サーバでは Stable版の夜間自動適用結果を確認する。手動の場合は画面で「今すぐ確認」→「更新して再起動」を実行する。失敗したときは 16.5 の手順で自動的に旧版へ戻る。
7. 重大な不具合が見つかった版は、Release を削除するか prerelease に戻し、修正版を出す。

## 18. 将来計画（ロードマップ）

### 18.1 Windows タスクトレイ常駐アプリ（GUI 管理メニュー）

Windows 本番環境では実行ファイルを `C:\Program Files\otokuman\`、データ・設定ファイルを `C:\ProgramData\otokuman\` に分離して配置する（4章）。この構成では管理操作のたびに管理者 PowerShell から `otokuman-ctl.ps1` を実行したり、隠しフォルダ配下の `config.yaml` を探して開いたりする負担がある。

そのため、将来の拡張として Windows タスクトレイ（通知領域）に常駐する管理アプリを提供する計画とする。

- **基本動作**：一般ユーザー権限でログオン時にタスクトレイへ常駐し、サービスの稼働状態・異常をアイコンやツールチップで把握できるようにする。
- **サブメニュー（`otokuman-ctl.ps1` 相当の操作）**：
  - Web UI をブラウザで開く
  - 設定変更（`C:\ProgramData\otokuman\config.yaml` をテキストエディタで開く）
  - config 再読み込み（設定変更をサービスへ反映・再読み込み）
  - サービスの再起動・起動・停止・ステータス表示
  - アップデート確認／適用、OCR セットアップ、ヘルスチェック（`check`）、手動バックアップ、ログ／データフォルダを開く
- **セキュリティ・権限設計**：常駐プロセス自体は非特権で動作させ、Windows サービスの起動／停止／再起動や保護フォルダの編集など管理者権限が必要な操作の実行時のみ UAC 昇格を行う。

### 18.2 OCR 優先言語・文字セット設定（将来アイディア）

現在は日本の株主優待券・優待乗車券・クーポンを対象として、文字起こし言語と文字体系を**日本語（日本の常用漢字・新字体）固定**としている（RapidOCR 日本語専用モデル `LangRec.JAPAN` ＋ プロンプト制約 ＋ 簡体字→日本漢字正規化）。将来的に海外クーポン等へ広げる場合は、`config.yaml` 等で OCR の優先言語順（例：`["ja", "en"]`）を設定可能にすることを検討する。
