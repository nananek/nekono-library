# nekono-library 設計書

- 状態: 第3版（2026-12-29）
- 対象: 電子書籍ライブラリアプリ `nekono-library`

## 1. 概要

nekono-library は、PDF と GoodNotes 6 の `.goodnotes` を同じ蔵書として管理し、Web・iPad PWA・Flutter から読んで書き込める電子書籍ライブラリです。サーバーは Go の単一バイナリで書き、PostgreSQL と PGroonga に蔵書・注釈・検索索引を置きます。配布は Docker Compose と Tailscale サイドカーで行い、tailnet 内にだけ HTTPS 公開します。

主な決定は次のとおりです。

- サーバーは Go。Python などの別プロセスは置かない。
- DB は PostgreSQL、日本語全文検索は PGroonga を使う。
- オブジェクトストレージは VersityGW の POSIX バックエンド（普通のファイル＋xattr）に置く。
- コンテナ間の通信は Unix ドメインソケット（UDS）に統一する。外部ネットワークを持つのは `tailscale` と、そのネットワーク名前空間を共有する Caddy だけにする。`app`、`db`、`storage` は `network_mode: none` にする。
- 人間の認証はユーザー名＋パスワードで開始し、ログイン後にパスキー（WebAuthn）を登録する。パスワードは Argon2id のハッシュだけを `.env` に置く。パスキー登録後はパスキーを必須にし、ホストの CLI でパスキーを全削除すればパスワードに戻せる。DB にはパスワードを持たない。
- 各フロントは書籍の背景ページ・本文・目次・注釈を端末にキャッシュし、オフラインで閲覧と書き込みができるようにする。
- PDF でも `.goodnotes` でもないスキャン画像の本は、トップに `meta.json` を置いた決まった形の ZIP で取り込めるようにする。
- 取り込みは監視フォルダの走査ではなく、UI のアップロード（ドラッグ＆ドロップとメタデータ入力）と MCP からのアップロードで行う。
- 書き出しは PDF のみとする。`.goodnotes` への書き出しは対象外。
- PDF 処理は UniPDF を使う。ライセンスは AGPL-3.0 とし、リポジトリ全体を AGPL-3.0 で公開する。
- フロントエンドは Web/PWA と Flutter（Android スマートフォン、Linux）の2つ。
- 蔵書の管理は MCP からも行えるようにする。エージェントによる編集と削除は、人間が承認してから実行する。
- iPad の Apple Pencil で快適にマーキングできることを描画の目標に置く。実機で計測しながら詰める。

## 2. 要件と対応方針

| 要件 | 設計 |
|---|---|
| 蔵書の集中管理 | Go の `app`、PostgreSQL の `db`、オブジェクトストレージの `storage` を Docker Compose で動かす |
| 背景素材と書き出しの保存 | VersityGW（POSIX + xattr）を UDS 経由で使い、`app` から S3 API で読み書きする。原本の長期保存はユーザーが行う |
| コンテナ間通信 | 共有ボリューム上の UDS。`app`、`db`、`storage` は `network_mode: none`。ネットワークを持つのは `tailscale` と、その名前空間を共有する Caddy だけ |
| Tailscale サイドカー | tailscale serve が 443 を TLS 終端し、UDS の `app.sock` へ転送する。Caddy を `network_mode: service:tailscale` で動かし、80 → 443 のリダイレクトを担う |
| 認証 | 人間はユーザー名＋パスワード（Argon2id ハッシュを `.env` に置く）で初回ログインし、パスキー（WebAuthn）を登録する。パスキー登録後はパスキー必須で、CLI で解除できる。エージェントは発行時に一度だけ表示するトークンで、サーバーにはハッシュだけを保存する |
| オフライン | 背景ページ画像を不変キーで端末にキャッシュし、本文・目次・注釈も持つ。編集はキューに貯めて再接続時に同期する |
| `.goodnotes` / `.pdf` 読み込み | アップロードで受け取り、取込パイプラインで解析して書誌・ページ・注釈・本文と背景素材を保存する。取り込んだファイル自体は処理後に消す |
| アップロード | 分割送信のセッション API。Web/PWA はドラッグ＆ドロップとメタデータ入力、MCP はエージェントからのアップロードツールを使う |
| スキャン本の取り込み | トップに `meta.json` を置いた ZIP（画像は JPEG / PNG、OCR テキストと単語 bbox は任意）を `source_kind=images` として同じページモデルに入れる |
| 階層とタグ | `folders` のツリーと `tags` の多対多。検索の絞り込みに使う |
| 全文検索 | PGroonga でページ本文を索引。手書き認識とテキストボックスも対象にする |
| OCR テキストの修正 | ページ単位の API と、ドキュメント単位の承認付き MCP ツールでテキスト層だけを直す。背景の PDF と画像は変えない |
| GoodNotes 互換の書き込み | ペン・マーカー・テキストボックス・消しゴムの操作系を提供し、PDF に焼き込む |
| PDF 互換のアウトライン | 目次を DB のツリーで保持し、PDF のしおりとして読み書きする |
| 書き出し | PDF（注釈あり・なし）。`.goodnotes` 書き出しは行わない |
| AI エージェント向け MCP | `/mcp` に検索・本文・目次のツールと、承認付きの蔵書管理ツールを公開 |
| フロントエンド | Web UI / iPad PWA と Flutter（Android、Linux） |

## 3. 全体構成

```
 [Web UI / iPad PWA]   [Flutter (Android / Linux)]   [AI agent (MCP)]
          | HTTPS / HTTP (tailnet)
          v
 +-- tailscale (hostname: library) ----------------------------+
 |  443: TLS terminate -> unix:/run/library/app.sock            |
 |  Caddy (shares this netns): :80 -> https:// redirect         |
 +----------------+-------------------------------------------+
                  | UDS (run-edge volume)
                  v
   app: Go single binary (network_mode: none)
        API / SSE / MCP / embedded PWA / job worker
        | UDS                             | UDS
        v                                 v
   db: PostgreSQL + PGroonga       storage: VersityGW (POSIX + xattr)
   /var/run/postgresql             /run/storage/s3.sock
   (network_mode: none)            (network_mode: none)

   local volume: app-cache/ (page image cache, rebuildable)
```

- コンテナは `app`、`db`、`storage`、`caddy`、`tailscale` の5つです。`caddy` だけが `network_mode: service:tailscale` で tailscale のネットワーク名前空間を共有し、80 番で待ち受けます。`app`、`db`、`storage` は `network_mode: none` で、共有ボリューム上の UDS だけで通信します。
- ジョブは `app` 内の goroutine ワーカーが `jobs` 表を `FOR UPDATE SKIP LOCKED` で取得して処理します。負荷が増えた場合はワーカーを別コンテナへ分けられます。
- 通信は HTTP/1.1 上の JSON REST、Server-Sent Events（進捗通知）、バイナリ配信で構成します。gRPC と WebSocket は使いません。
- 認証はユーザー名＋パスワードとパスキー（WebAuthn）、エージェント用トークンに分けます。単一オーナーなのでユーザー管理と OAuth は置きません。詳細は 5.5 と 12.4 に書きます。
- ページ画像は要求された幅で Go が UniPDF により描画し、`app-cache` に置きます。返すのは背景だけで、注釈はクライアントがベクターで重ねます。

## 4. 技術選定

| 領域 | 採用 | 理由 |
|---|---|---|
| 言語 | Go | 標準 `net/http` と `go:embed` で HTTP と PWA 配信が完結する。PDF 編集を1つのライブラリで賄える |
| PDF | UniPDF（AGPL-3.0） | 描画、座標付きテキスト抽出、しおり、パスと文字の描画、ページ結合を1つのライブラリで扱える |
| DB | PostgreSQL | 日本語検索の拡張、トランザクション、将来のワーカー分離に耐える |
| 全文検索 | PGroonga | 日本語を形態素解析なしで索引でき、フレーズ検索、ハイライト、スニペット、類義語辞書を DB 側で持てる |
| DB ドライバ | `pgx/v5` | PostgreSQL の機能を素直に使える。UDS 接続に対応する |
| オブジェクトストレージ | VersityGW v1.12.0（Apache-2.0） | 普通のファイルシステムを S3 にする。オブジェクトはキーと同じパスのファイル、メタデータは xattr。ファイルとして直接読め、既存のバックアップ手段を使える。UDS 待受に対応する |
| 画像デコード | Go の画像ライブラリ（image） | スキャン本の JPEG / PNG の検証、寸法取得、表示用画像の生成に使う。独自デコーダは持たない |
| MCP | 公式 Go SDK | Streamable HTTP のサーバー実装を自力で書かずに済む |
| スキーマ管理 | 埋め込み SQL のマイグレーション | 起動時に適用し、外部ツールを要らないようにする |

検索は `Searcher` インターフェース越しに呼び出します。索引は DB の本文から再構築できるため、PGroonga を別のエンジンに替えるときは実装の差し替えと再索引で対応できます。

### 4.1 既存実装の引き継ぎ

既存のビューアと蔵書検索 MCP の実装があり、そこで使われている挙動を新サーバーでも引き継ぎます。

- 検索の正規化: NFKC、大文字小文字の統一、空白の除去。手書き認識が語の途中に空白や全角文字を混ぜるため、`国 会 中 心` でも `国会中心` に当てる。
- ビューアのディープリンク: `#/doc/{id}/{page}` と `#/lib/{folder}`。ページ位置を URL に持つ。
- MCP のツール名とレスポンス項目: `search_notes`、`read_page_text`、`search_within_document` などの名前、`doc_id`、`match_offset`、`word_boxes`、`viewer_url` を揃える。すでに登録済みの MCP クライアントを設定し直さずに移行できるようにする。

## 5. データモデル

### 5.1 テーブル

| テーブル | 主な列 | 内容 |
|---|---|---|
| `books` | `id`, `title`, `author`, `folder_id`, `source_kind`(pdf/goodnotes/images), `sha256`, `page_count`, `cover_path`, `lang`, `meta`(jsonb), `deleted_at`, `created_at`, `updated_at` | 書誌。`sha256` で重複取込を防ぐ。削除は `deleted_at` を立てる |
| `folders` | `id`, `parent_id`, `name`, `sort_key` | 任意深さの階層。兄弟間で名前一意 |
| `tags` / `book_tags` | `id`, `name` / `book_id`, `tag_id` | タグと多対多 |
| `pages` | `book_id`, `idx`, `width_pt`, `height_pt`, `bg_ref`(jsonb), `text`, `search_text`, `text_source`, `text_revision`, `words`(jsonb) | ページ寸法、本文、検索用の正規化文字列、単語 bbox（PDF pt、`[off, len, x, y, w, h]`） |
| `page_text_revisions` | `book_id`, `page_idx`, `revision`, `text`, `search_text`, `words`(jsonb), `source`, `created_by`, `created_at` | テキスト層の履歴。初回取込と手修正を残す |
| `elements` | `book_id`, `page_idx`, `elem_id`, `kind`, `data`(jsonb), `lww_counter`, `lww_hash`, `deleted`, `updated_at` | 注釈の現在状態 |
| `ops` | `cursor`(bigserial), `op_id`(uuid, unique), `book_id`, `page_idx`, `elem_id`, `kind`, `payload`(jsonb), `counter`, `hash`, `device_id`, `ts` | 追記専用の操作ログ。クライアント同期のカーソル |
| `outlines` | `book_id`, `node_id`, `parent_id`, `title`, `page_idx`, `sort_key` | 目次のツリー |
| `jobs` | `id`, `kind`, `args`(jsonb), `state`, `progress`, `error`, `created_at`, `started_at`, `finished_at` | 取込と書き出しのジョブ |
| `uploads` | `id`, `state`, `filename`, `size`, `sha256`, `received`, `object_key`, `metadata`(jsonb), `job_id`, `expires_at`, `created_at` | 分割アップロードのセッション |
| `devices` | `id`, `name`, `last_seen` | 端末識別。LWW のタイブレークにも使う |
| `users` | `id`, `display_name`, `created_at` | オーナー1人。パスワード列は持たない |
| `passkeys` | `id`, `user_id`, `credential_id`, `public_key`, `sign_count`, `transports`, `aaguid`, `backup_eligible`, `backup_state`, `label`, `created_at`, `last_used_at` | パスキーの公開鍵情報 |
| `auth_challenges` | `id`, `kind`, `challenge`, `user_id`, `expires_at`, `used_at` | 登録・ログインのチャレンジ。1回限り |
| `sessions` | `id`, `token_hash`, `user_id`, `created_at`, `expires_at`, `last_seen_at`, `revoked_at`, `user_agent` | 人間のセッション。トークンはハッシュ保存 |
| `agent_tokens` | `id`, `name`, `token_hash`, `scopes`, `created_at`, `last_used_at`, `revoked_at` | エージェント用トークン。ハッシュ保存 |
| `approvals` | `id`, `tool`, `scope_type`, `scope_id`, `args`(jsonb), `args_hash`, `summary`(jsonb), `state`(pending/approved/denied/expired/executed/failed), `requested_by`, `decided_at`, `decided_by`, `expires_at`, `result`(jsonb) | エージェントの編集・削除の承認依頼 |
| `audit_log` | `id`, `actor_type`, `actor`, `action`, `target`, `detail`(jsonb), `created_at` | 承認と実行の履歴 |

ID は UUID、時刻は `timestamptz`、構造化データは `jsonb` で持つ。

### 5.2 注釈の正規モデル

座標系は PDF pt、原点左上、y 下向きに統一します。GoodNotes 内部座標は PDF pt の 11/6 倍なので、変換は `pt = gn × 6/11` です。

```json
{"id": "uuid", "type": "stroke", "tool": "pen", "color": [0.1, 0.1, 0.1, 1.0],
 "width": 2.0, "points": [[x, y, 0.8]]}

{"id": "uuid", "type": "stroke", "tool": "marker", "color": [1.0, 1.0, 0.0, 0.5],
 "width": 12.0, "points": [[x, y, 0.5]]}

{"id": "uuid", "type": "text", "frame": [x, y, w, h], "text": "本文",
 "font": "sans", "font_size": 10.0, "color": [0.0, 0.0, 0.0, 1.0], "align": "left"}

{"id": "uuid", "type": "image", "attachment": "sha256", "frame": [x, y, w, h]}
```

取り込んだ画像は `attachments` として blob 参照を持ちます。`.goodnotes` のパック形式ストロークは、既存の解析結果と同じく始点と終点を結ぶ直線で近似します。点の3番目の値は筆圧（0〜1）で、省略時は 1 として扱います。

### 5.3 同期

- 編集は `ops` への追記で表します。操作は `{op_id, page_idx, elem_id, kind: upsert|delete, element, lww: {counter, hash}, device_id}` を持ちます。
- 競合は要素単位の LWW で解決します。カウンタ、ハッシュ、`device_id` の順で勝者を決めます。
- クライアントは `GET /changes?since=<cursor>` で差分を取り、`POST /ops` で操作を送ります。`op_id` により再送しても二重登録しません。
- 消しゴムは要素ごとの `delete` です。ストロークの部分消しは v1 では扱いません。

### 5.4 オブジェクトストレージ

背景素材、添付、書き出しは S3 互換のオブジェクトストレージに置き、DB にはオブジェクトキーだけを持ちます。取り込んだファイルそのものは長期保存しません。原本の保管はユーザーの責務です。

- バケットは `library` の1つです。キーは `assets/<sha256>`（背景 PDF・添付画像・スキャン本のページ画像）、`exports/<job-id>.pdf`（書き出し）、`uploads/<upload-id>`（アップロード中）です。キーは ASCII の固定形だけを使い、`..` や末尾スラッシュを含めません。
- アプリは `BlobStore` インターフェース越しに操作します。本番は S3 実装、開発とテストはローカルディレクトリ実装を使います。
- S3 クライアントは `http://storage` を宛先にし、HTTP トランスポートの DialContext で `/run/storage/s3.sock` に接続します。TCP は使いません。
- ページ画像などの派生ファイルはオブジェクトストレージに置かず、再生成できるローカルキャッシュ（`app-cache` ボリューム）に書きます。
- 書き出しは `exports/` に置き、7日を過ぎたものをアプリの定期ジョブで削除します。ストレージのライフサイクル API には頼りません。
- ストレージのファイルシステムはユーザー xattr に対応している必要があります。XFS か Btrfs、または `ea_inode` を有効にした ext4 を使います。
- `VGW_FSYNC=true` を設定し、書き込みを fsync してから応答させます。
- マルチパートのパート情報も xattr に入るため、1パートを 16MB 程度にしてパート数を抑えます。
- バックアップは xattr を保持する形で取ります。`rsync -aX`、`tar --xattrs`、ファイルシステムのスナップショットのいずれかを使い、復元テストで ETag や Content-Type が残ることを確かめます。
- ファイルシステムに直接書き込まず、読み書きは S3 経由に統一します。直接変更すると ETag などの xattr が古くなります。
- 取り込んだファイル（PDF、`.goodnotes`、スキャン本 ZIP）は処理が終わったら消します。サーバーは原本の長期保存を保証しません。重複判定のために `books.sha256` にハッシュだけを残します。
- 取り込み時に再利用する素材を `assets/<sha256>` へ展開します。`.goodnotes` は埋め込み背景 PDF チャンクと添付画像を抽出し、PDF は入力をそのまま背景 PDF として使い、スキャン本はページ画像を置きます。
- PDF と `.goodnotes` の背景はベクターの PDF のまま保持し、表示する幅ごとに UniPDF が描画します。ページ画像に焼き直して正本にはしません。焼き直すと劣化し、容量が増え、テキスト層と注釈の情報が落ちて再処理できなくなります。
- サーバーのバックアップ対象は DB と `assets/` です。元の `.pdf` や `.goodnotes` を失うと再取込はできませんが、取り込み済みの本の閲覧・検索・注釈・PDF 書き出しは `assets/` と DB だけで成立します。

### 5.5 認証とセッション

- ユーザーはオーナー1人です。`LIBRARY_USERNAME` と `LIBRARY_PASSWORD_HASH`（Argon2id）を `.env`（または Docker secret）に必ず置きます。ハッシュは CLI で標準入力から生成し、平文は保存もログ出力もしません。未設定ならサーバーは起動しません。
- ログインはユーザー名とパスワードの通常のフォーム（`username` / `password`、`autocomplete="username"` と `autocomplete="current-password"`）で行い、パスワードマネージャが保存できるようにします。ログイン試行にはレート制限を掛けます。
- 初回ログインのあとにパスキーを登録します。パスキーが1つ以上あるときはパスワードログインを無効にし、パスキーを必須にします。追加のパスキー登録はログイン済みの画面から行います。
- パスキーを失った場合は、ホストで `docker compose exec app /library-server auth clear-passkeys` を実行します。全パスキーとセッションが消えてパスワードログインに戻るので、ログインしてパスキーを登録し直します。
- パスキーは WebAuthn で登録します。サーバーが保存するのは credential_id、公開鍵（COSE）、署名カウンタ、トランスポート、バックアップ状態、ラベルだけです。秘密鍵は端末のパスキーストアにあり、サーバーへ送られません。
- RP ID は tailnet のホスト名、Origin はその HTTPS URL にします。ホスト名を変えるとパスキーは無効になるため、CLI でパスキーを消してパスワードから登録し直します。
- チャレンジは 32 バイトの乱数で、有効期限は5分、1回限りです。ログインの試行にはレート制限を掛けます。
- セッションは 256 ビット乱数のトークンで、サーバーは SHA-256 ハッシュだけを保存します。Web/PWA には HttpOnly・Secure・SameSite=Lax の Cookie を渡し、Flutter には同じトークンを端末の安全なストレージに保存させます。有効期限は30日で、端末ごとに失効できます。
- ログイン時は `userVerification: required` を要求し、可能なら resident key を使います。
- エージェント用トークンは 256 ビット乱数で、発行時に一度だけ表示します。DB には SHA-256 ハッシュとスコープだけを保存し、読み取りと提案だけに使えます。再発行と失効ができます。
- DB の接続は UDS のみで、パスワードを使いません。TCP は待ち受けず、ソケットの置き場の所有権とパーミッションで接続を制限します。

## 6. 取り込み

### 6.1 アップロード

監視フォルダは置かず、クライアントからアップロードセッションで送ります。サーバーに egress はないので、外部 URL を取りに行く方式も作りません。

1. クライアントが `POST /uploads` で `{filename, size, sha256?}` を送り、`{upload_id, chunk_size, expires_at}` を受け取ります。セッションかエージェント用トークンで呼べます。
2. `PUT /uploads/{id}?offset=N` に分割して送ります。オフセットを指定して再開でき、サーバーは S3 のマルチパートを `uploads/<id>` に向けて組み立てます。
3. 全バイトが揃ったら `POST /uploads/{id}/complete` にメタデータ（`title?`, `author?`, `folder_id?` / `folder_path?`, `tags?`）を付けて呼びます。`folder_path` が無ければフォルダを作ります。省略時はファイル名をタイトルにします。
4. サーバーは SHA-256 を計算し、取込済みなら既存の書誌を返します。新しいファイルは取込ジョブを `jobs` に積みます。
5. ファイル種別は拡張子ではなく中身で判定します（PDF、`.goodnotes` の ZIP、ルートに `meta.json` があるスキャン本 ZIP）。解析が成功したら背景 PDF やページ画像を `assets/<sha256>` へ出し、DB へ1トランザクションで書きます。
6. 取込に成功したらアップロードと一時オブジェクトを消します。失敗したら書誌を作らず、同じように消します。24時間で完了しなかったアップロードも定期ジョブで消します。

Web/PWA では、蔵書一覧のフォルダへファイルをドラッグ＆ドロップするか「アップロード」ボタンを押すと、メタデータ入力（タイトル、著者、タグ、取り込み先フォルダ）を開きます。進捗、一時停止と再開、キャンセルを表示します。Flutter ではファイル選択と共有メニューから同じ API を使います。

### 6.2 PDF

- 書誌、ページ寸法、目次を読みます。
- テキスト層を座標付きで抽出し、単語 bbox とページ本文を作ります。
- テキストのないスキャン PDF は検索対象外です。OCR は行わず、必要になったら後段のジョブとして追加できる形にします。

### 6.3 `.goodnotes`

既存の `.goodnotes` 形式調査の解析結果を Go に移植します。

- `index.events.pb` からタイトル、ページ順（type 54 の順序キー昇順から type 55 の削除分を除く）、ページ寸法、背景参照、目次（type 65 の最新 LWW）を読みます。
- 背景は type 2 → type 6 → `attachments/` の PDF または画像を解決します。100 ページ単位のチャンク分割を考慮し、元 PDF のページ番号からチャンク内のページを引きます。
- 本文は埋め込み PDF のテキスト層から抽出し、`search/` の手書き認識結果とテキストボックスの RTF を加えます。
- 注釈は `notes/<entryUUID の最終バイト + 1>` のレコードから、ストローク（field 7）、画像（field 1）、テキストボックス（field 8）を取り込みます。

### 6.4 スキャン本パッケージ（ZIP）

スキャン画像をそのまま保管している本は、決まった形の ZIP にまとめて取り込みます。`source_kind=images` として PDF や `.goodnotes` と同じページモデルに入れるので、閲覧・検索・注釈・書き出しは共通の処理を使えます。

```
book.zip
  meta.json
  pages/
    0001.jpg
    0002.png
  ocr/
    0001.txt
    0002.txt
```

- 判定は ZIP ルートの `meta.json` に `"format": "nekono-library-scan/1"` があることで行います。拡張子は `.zip` です。
- ページ画像の対応形式は JPEG と PNG だけです。形式判定、寸法取得、デコードは Go の画像ライブラリに任せ、独自デコーダは持ちません。EXIF の向きは取り込み時に反映して正規化します。
- ページ順は `pages` 配列の順で固定します。ページの追加と削除は v1 では扱いません。

`meta.json` の例は次のとおりです。

```json
{
  "format": "nekono-library-scan/1",
  "title": "書名",
  "author": "著者",
  "language": "ja",
  "dpi": 300,
  "tags": ["民事法"],
  "folder": "演習/民事",
  "cover": "pages/0001.jpg",
  "pages": [
    {
      "file": "pages/0001.jpg",
      "text_file": "ocr/0001.txt",
      "width_pt": 432.0,
      "height_pt": 576.0
    },
    {
      "file": "pages/0002.png",
      "text": "OCR テキストを直接書いてもよい",
      "words": [[0, 4, 40.0, 60.0, 120.0, 18.0]]
    }
  ],
  "outline": [
    {"title": "第1章", "page": 1, "children": []}
  ]
}
```

- `format`、`title`、`pages` は必須です。`pages` は1件以上必要です。
- 各ページは `file` が必須で、`text` か `text_file` のどちらか、任意で `words` と `width_pt` / `height_pt` を持ちます。`words` は `[文字オフセット, 文字数, x, y, w, h]`（PDF pt）です。
- `width_pt` / `height_pt` が無いページは、画素数と `dpi`（既定 72）から pt を計算します。
- `outline` は入れ子で持ち、`page` は 1 始まりです。`tags`、`folder`、`cover` は任意です。`cover` が無い場合は 1 ページ目を使います。
- 未知のフィールドは消さずに `books.meta` に残します。

取り込みでは次を検証し、失敗したら書誌を作らずジョブを失敗させます。

- ZIP のエントリ数、展開後の合計サイズ、1ファイルのサイズに上限を設け、`..` や絶対パス、シンボリックリンクを拒否する。
- 参照されたページ画像が存在し、JPEG か PNG としてデコードでき、画素数の上限に収まることを確認する。宣言された `width_pt` と実際の寸法の食い違いは警告に留める。
- `outline` の `page` がページ数の範囲内であることを確認する。

- ページのテキスト層は後から修正できます。背景の PDF やページ画像は変えず、検索とテキスト選択に使う `pages.text` / `search_text` を更新します。
- 修正は `page_text_revisions` に履歴として残します。初回取込のテキストも revision 1 として保存し、任意のリビジョンへ戻せます。
- `words`（単語 bbox）は本文と対応している間だけ使います。テキストを直して `words` を渡さなかった場合は無効にし、そのページのヒット矩形はページ単位にします。単語 bbox を更新する場合は本文の文字数に合うことを検証します。
- 保存先は、ページ画像を1枚ずつ `assets/<sha256>` に置きます。ZIP 自体は取込後に消します。OCR テキストと単語 bbox は `pages.text` / `search_text` / `words` に入れ、PDF と同じく PGroonga で検索します。テキストの無いページは検索対象外です。`.goodnotes` のときと同じく、表紙とページ画像は要求時に描画して `app-cache` に置きます。

## 7. 検索

検索の応答性と表記揺れへの強さを両立させるため、正規化した文字列に PGroonga の索引を張ります。正規化は既存の蔵書検索 MCP と同じく NFKC、大文字小文字の統一、空白の除去です。手書き認識は同じ語を `国会中心立法の原則`、`国 会 中 心 立 法 の 原 則` のように出力するため、空白と全角半角を無視しないと当たりません。

- `pages.text` は元の本文、`pages.search_text` は正規化後の文字列とします。索引は `search_text` に張ります。
- クエリも同じ規則で正規化し、PGroonga の部分一致・フレーズ検索で引きます。語の途中に空白がある本文にも当たります。
- 正規化した位置は、`normalize_with_offsets` と同じ対応表で元の本文の文字位置へ戻します。スニペットと `match_offset` は元の本文の位置で返し、`words` の bbox と突き合わせてページ上のハイライト範囲を作ります。
- 検索の既定は全書籍の本文で、フォルダ配下、タグ、書籍 ID を SQL の JOIN で絞り込みます。順位は PGroonga のスコアとページ順を組み合わせます。
- 手書き認識の行は既存ビューアと同じく `✍` を付けて本文から区別し、`read_page_text` では `handwriting` として分けて返します。
- 検索結果の各ヒットは書籍 ID、タイトル、ページ番号、スニペット、本文の文字範囲（`match_offset`）、`viewer_url` を持ちます。
- **未実装（後日必ず実装する）**: ビューア内で現在開いている本の全文検索。検索窓から `doc_id` を絞った検索を呼び、ヒット一覧から該当ページへ遷移し、`words` の bbox を使ってページ上でヒット箇所をハイライトする。ページ内の前後ヒット移動もできるようにする。

## 8. 編集

- ペン: ポインタの軌跡を間引いたストローク。色と幅を選ぶ。
- マーカー: 半透明の太いストローク（既定色は黄色、既定アルファ 0.5）。ストローク全体を1本のパスとして1回で描き、乗算合成で下のページ画像・文字を残す。PDF 書き出しでも透明度とブレンドを設定する。
- テキスト: テキストボックスを置き、内容、位置、サイズ、色、フォントサイズを編集する。
- 消しゴム: 要素を削除する。
- 取り消しとやり直しは端末内で操作を積み、サーバーには逆操作を送る。

### 8.1 Apple Pencil と描画の応答性

iPad PWA での Apple Pencil のマーキングを快適にすることを目標にします。遅延や滑らかさの合格線は、実機で測ってから決めます。

- 入力は Pointer Events を使う。`pointerType === "pen"` をペンとして扱い、`getCoalescedEvents()` で取りこぼしたサンプルを拾う。`getPredictedEvents()` は表示の先端にだけ使い、保存はしない。
- 筆圧と傾きを点の属性に持たせ、ペンは筆圧で線幅を変える。マーカーは点ごとの筆圧や透明度で変えず、一定の幅とアルファ（既定 0.5）で描く。
- ペンが画面に触れている間は指の入力を無視し、パーム入力で線が混ざるのを防ぐ。`touch-action: none` でページのスクロールとピンチズームを止める。
- Canvas を確定済みレイヤーと描画中レイヤーの2枚に分ける。ストローク中は上だけを描き直し、確定時に下へ合成する。全ストロークの再描画はしない。
- サーバーへの送信はストロークの確定時に1操作としてまとめる。線を引いている間にネットワーク応答を待たない。
- 表示と PDF 書き出しの両方で、点列を二次ベジェで補間する。保存時だけ点を間引く。
- Safari で取れない属性は既定値で進める。揃う API が変わったら実機で測り直す。

## 9. 書き出し

書き出しは async ジョブとして実行し、完了後にダウンロード URL を返します。

- **PDF（注釈なし）**: PDF 由来の本は `assets/` の背景 PDF をそのまま返します。`.goodnotes` 由来の本は、ページごとの背景 PDF を順に結合して1冊の PDF を作ります。スキャン本はページ画像をページ寸法の PDF ページにして並べます。
- **PDF（注釈あり）**: 背景の上に注釈をベクターで描きます。ストロークは線、マーカーは透明度付きの線、テキストは埋め込みフォント（Noto Sans JP）で描きます。
- **しおり**: DB の目次ツリーを PDF の TOC として書き込みます。
- **置き場所**: 書き出しファイルはオブジェクトストレージの `exports/<job-id>.pdf` に置き、7日を過ぎたら定期ジョブで削除します。
- **`.goodnotes` 書き出し**: 行いません。

## 10. アウトライン

- DB の `outlines` を目次の唯一の正とします。
- 取り込みは PDF の TOC と `.goodnotes` の type 65 から行います。
- 編集は木の追加、削除、タイトル変更、対象ページ変更で行います。
- 書き出しは PDF の TOC として行います。

## 11. API（`/api/v1`）

| メソッド・パス | 用途 |
|---|---|
| `GET /books` | 一覧。`folder`, `tag`, `q`, `sort`, `limit`, `cursor` |
| `POST /uploads` | アップロードセッション作成。`filename`, `size`, `sha256?` |
| `PUT /uploads/{id}?offset=` | 分割したバイト列を送る。オフセットで再開できる |
| `POST /uploads/{id}/complete` | メタデータを付けて取込を開始。ジョブ ID を返す |
| `DELETE /uploads/{id}` | アップロードを中止する |
| `GET /books/{id}` / `PATCH` / `DELETE` | 書誌取得、タイトル・フォルダ・タグの更新、削除 |
| `GET /books/{id}/pages/{n}` | ページ寸法、本文、単語 bbox、注釈スナップショット、`text_revision` |
| `PATCH /books/{id}/pages/{n}/text` | OCR テキスト層を更新。`text`, `words?`, `revision`（楽観ロック）を送る。`search_text` を更新して再検索可能にする |
| `GET /books/{id}/pages/{n}/text/revisions` | テキスト層の履歴一覧 |
| `POST /books/{id}/pages/{n}/text/restore` | 指定したリビジョンへ戻す |
| `GET /books/{id}/pages/{n}/image?w=1600&v={etag}` | 背景ページ画像。`v` 付きで不変キャッシュ |
| `GET /books/{id}/offline-manifest?w=1600` | オフライン保存用のページ一覧、画像 URL と ETag、本文、目次、注釈カーソル |
| `GET /books/{id}/outline` / `PUT` | 目次の取得と更新 |
| `GET /books/{id}/changes?since=` | 注釈の差分 |
| `POST /books/{id}/ops` | 注釈操作の追記（冪等） |
| `GET /folders` / `POST` / `PATCH` / `DELETE` | フォルダツリー |
| `GET /tags` | タグ一覧 |
| `GET /search` | 全文検索 |
| `POST /books/{id}/exports` | 書き出しジョブ作成（`annotations: true|false`） |
| `GET /jobs/{id}` / `GET /exports/{id}/file` | 進捗と結果のダウンロード |
| `GET /events` | SSE。取込、書き出し、承認依頼の状態変化を配信 |
| `POST /auth/password/login` | ユーザー名とパスワードでログイン（パスキー未登録のときだけ有効）。成功でセッション Cookie を発行 |
| `POST /auth/passkeys/login/options`、`POST /auth/passkeys/login/verify` | パスキーによるログイン。成功でセッション Cookie を発行 |
| `POST /auth/passkeys/register/options`、`POST /auth/passkeys/register/verify` | ログイン済みセッションでパスキーを追加（初回登録を含む） |
| `GET /auth/me`、`POST /auth/logout` | ログイン中の情報、ログアウト |
| `GET/POST /auth/passkeys`、`DELETE /auth/passkeys/{id}` | パスキーの一覧、追加、削除（ログイン済みのみ） |
| `GET /auth/sessions`、`DELETE /auth/sessions/{id}` | セッションの一覧と失効 |
| `GET/POST /agent-tokens`、`DELETE /agent-tokens/{id}` | エージェント用トークンの発行（一度だけ表示）と失効 |
| `GET /approvals?state=pending` | 承認待ちの一覧（人間のセッション） |
| `GET /approvals/{id}` | 承認の状態と実行結果（セッションまたはエージェント用トークン） |
| `POST /approvals/{id}/approve` / `deny` | 承認・却下（人間のセッションのみ） |
| `/mcp` | MCP（Streamable HTTP） |

エラーは `{"error": {"code", "message"}}` の形に統一し、OpenAPI 定義を生成します。

## 12. MCP

### 12.1 読み取りツール

ツール名とレスポンス項目は既存の蔵書検索 MCP に合わせます。`doc_id` は書籍 ID で、`book_id` も別名として受け付けます。

| ツール | 引数 | 戻り値 |
|---|---|---|
| `list_notes` | `folder?`, `tag?` | 書誌一覧（`doc_id`, `title`, `pages`, `folder`, `cover`, `viewer_url`） |
| `get_document_info` | `doc_id` | タイトル、ページ数、目次件数、検索可能ページ数、`viewer_url` |
| `get_outline` | `doc_id` | `[{page, title, viewer_url}]` |
| `read_page_text` | `doc_id`, `page`, `include_handwriting?`, `offset?`, `limit?` | 本文、手書き認識、ページ寸法、`truncated`、`viewer_url` |
| `read_page_annotations` | `doc_id`, `page`, `include_points?` | ストローク要約、画像、テキストボックス |
| `search_notes` | `query`, `doc_id?`, `folder?`, `tags?`, `max_results?` | 横断ヒット（`doc_id`, `doc_title`, `page`, `text`, `match_offset`, `viewer_url`） |
| `search_within_document` | `doc_id`, `query`, `max_results?` | ページ内ヒットと `word_boxes` |
| `read_page_image` | `doc_id`, `page`, `format?` | 背景画像の情報とリソース参照 |
| `get_chunk_text` | `doc_id`, `page`, `max_chars?` | ページ本文の分割 |
| `list_folders` | なし | フォルダツリー |
| `list_tags` | なし | タグと件数 |
| `get_approval` | `approval_id` | 承認の状態と実行結果 |

結果には必ず書籍 ID とページ番号を含め、引用できる形にします。既定の件数は既存に合わせ、`search_notes` は 20 件、`search_within_document` は 50 件とし、上限は 100 件です。本文を切り詰めたときは `truncated` で示します。`viewer_url` は `#/doc/{doc_id}/{page}` の形式です。リソース（`goodnotes://library` など）も既存と同じ名前で提供します。

### 12.2 蔵書管理ツール

削除と既存データの編集は、呼び出した時点では実行しません。承認依頼を作り、人間が承認してから実行します。

| ツール | 引数 | 種類 | 承認 |
|---|---|---|---|
| `create_upload` | `filename`, `size`, `sha256?` | 新規 | 不要 |
| `import_document` | `upload_id`, `title?`, `author?`, `folder_path?`, `tags?` | 新規取込 | 不要 |
| `get_job` | `job_id` | 状態確認 | 不要 |
| `create_folder` | `parent_id?`, `name` | 新規作成 | 不要 |
| `update_folder` | `id`, `name?`, `parent_id?` | 編集 | 要 |
| `delete_folder` | `id`, `recursive?` | 削除 | 要 |
| `update_document` | `doc_id`, `title?`, `author?`, `folder_id?`, `tags?` | 編集 | 要 |
| `update_outline` | `doc_id`, `outline` | 編集 | 要 |
| `update_document_text` | `doc_id`, `pages: [{page, text, words?, revision}]` | 編集（テキスト層） | 要（ドキュメント単位） |
| `delete_document` | `doc_id` | 削除 | 要 |

- 削除は論理削除で、後から復元できます。中身があるフォルダを消すときは `recursive: true` が要り、承認画面に削除対象の冊数とサブフォルダ数を出します。
- 承認の単位はドキュメントです。`update_document_text` は1冊分の複数ページの修正を1つの承認依頼にまとめます。承認画面には変更するページ数と、各ページの変更前後のテキスト、文字数の変化を出します。承認後は1トランザクションで適用し、どれかのページで `revision` が食い違ったら依頼全体を失敗させます。ページごとに承認依頼を分けません。
- 新規作成と取込は承認不要です。MCP からの取込は `create_upload` で枠を作り、エージェントが HTTP の `PUT /uploads/{id}` でバイトを送り、`import_document` でメタデータを付けて開始します。ファイルサイズと全体の容量上限を守らせます。

### 12.3 承認の流れ

1. エージェントが編集・削除のツールを呼ぶと、サーバーは引数を検証し、変更前と変更後の差分（対象書籍の一覧、リネーム、タグの増減、ページごとのテキスト変更など）を `approvals` に保存します。この時点では何も変更しません。`scope_type` と `scope_id` にドキュメントなどの単位を記録します。
2. MCP の戻り値は `{approval_id, status: "pending"}` です。承認の有効期限は 15 分とします。
3. `app` は SSE で Web/PWA に承認待ちを通知します。画面の「承認待ち」一覧に差分が表示され、人間が承認または却下します。
4. 承認時にサーバーが引数のハッシュを照合し、対象がまだ存在するかを再検証してから、1回だけ実行します。結果は `executed` または `failed` として記録し、`audit_log` に残します。
5. エージェントは `get_approval` で結果を取得します。`wait_approval`（最大 60 秒のロングポーリング）も用意します。
6. 期限切れと却下は実行しません。期限切れの依頼は、エージェントが新しい依頼として出し直します。

### 12.4 資格情報と権限

| 資格情報 | 用途 | 許可される操作 |
|---|---|---|
| 人間のセッション（ユーザー名＋パスワードまたはパスキーでログイン） | Web/PWA、Flutter | REST の読み書き、承認と却下、パスキーとエージェント用トークンの管理 |
| エージェント用トークン（UI で発行） | MCP | 読み取りツール、管理ツールの呼び出し、承認状態の確認 |

- エージェント用トークンは発行時に一度だけ表示し、サーバーには SHA-256 ハッシュだけを保存します。REST の変更系エンドポイントと承認エンドポイントは呼べません。例外はアップロード用の `/uploads` だけです。
- 承認できるのはパスキーでログインした人間のセッションだけです。エージェントが承認を自身で通す経路は作りません。
- 承認依頼の引数は保存後に変更できず、承認できるのは1回だけです。

## 13. フロントエンド

### 13.1 Web UI / iPad PWA

- ビルド不要の ES モジュールで書き、`go:embed` でバイナリに含めます。開発時はディスクから配信します。
- 画面構成と操作は既存ビューアを引き継ぎ、画面遷移は `#/`、`#/lib/{folder}`、`#/doc/{id}/{page}` のハッシュルートにします。現在ページと続きから読む位置を URL に持たせます。
- ページ描画はサーバーが返す背景画像を使い、テキスト選択は `words` を使った透明テキスト層で行います。
- 注釈は Canvas または SVG のオーバーレイに描きます。入力はポインターイベントで受け、描画は 8.1 の2層 Canvas 方式にします。ページめくりはキーボード、左右スワイプ、ビューア本体のコンパクトなページナビ（前/次アイコンとページ番号）で行い、表示は「全体表示」と「幅に合わせる」を切り替えられます。
- ビューア画面はページ画像、注釈キャンバス、折りたためる目次、ページナビ、アイコン中心の注釈ツールバーだけで構成します。ビューアのトップバーは蔵書一覧へ戻るボタンと、最近開いた本を切り替えられるタイトルボタンだけを置きます。本文や注釈 JSON のデバッグ表示は置きません。ビューアのクロームは落ち着いたダークテーマにし、蔵書一覧と設定画面は明るいテーマのままにします。
- 注釈ツールバーはペン・マーカー・テキスト・消しゴム・手のひら（閲覧）モードをアイコンで並べ、ペンとマーカーで別々の色・太さスロット（長押し/右クリックで調整、localStorage に保存）を持ちます。テキストはインライン編集と選択枠・移動・編集/削除ボタンを持ち、`font` は `sans`（Noto Sans JP）と `serif`（Noto Serif JP）を扱います。手のひらモードは書き込まずにページをパンします。
- 画面は蔵書一覧（フォルダ、タグ、検索）、ビューア（ページめくり、目次、注釈）、書き出しの3つです。蔵書一覧に承認待ちの件数と承認画面、アップロードを置きます。ファイルをフォルダへドラッグ＆ドロップするとメタデータ入力が開き、取り込み先の階層を選べます。ビューアのページメニューから OCR テキストを編集でき、変更前後を見比べて保存します。
- ログイン画面はユーザー名とパスワードの通常のフォーム（`username` / `password`、`autocomplete` 属性付き）で、パスワードマネージャが保存できるようにします。初回ログイン後にパスキーの登録を促し、登録済みなら以降はパスキーでログインします。パスキーがある間はパスワード欄を出しません。セッションは HttpOnly・Secure・SameSite の Cookie で持ちます。
- Service Worker でアプリ本体をキャッシュします。背景ページ画像は `?v=<etag>&w=` の不変 URL で Cache Storage に保存し、一度取ったページは再取得しません。
- 本文、単語 bbox、目次、注釈スナップショット、未同期の操作は IndexedDB に保存します。
- 蔵書画面から「オフライン保存」で1冊の全ページを進捗付きでダウンロードできます。閲覧中の冊は現在ページと前後数ページを先読みします。オフライン保存した冊は削除するまで残し、自動キャッシュは容量上限を超えたら古い順に捨てます。`navigator.storage.persist()` を要求し、使用容量と未同期件数を表示します。
- オフラインでできるのは、保存済みの冊の閲覧、本文選択、目次、注釈の追加・削除、保存済みの冊の本文検索です。できないのは、未保存の冊の閲覧、全蔵書検索、取込、書き出し、承認、書誌の変更です。
- オンライン復帰時と画面復帰時に、未同期の操作を `POST /books/{id}/ops` へ `op_id` 付きで順に送り、`GET /books/{id}/changes?since=` で差分を取って LWW で統合します。iOS Safari は Background Sync を当てにできないため、起動と復帰のたびに同期します。

### 13.2 Flutter（Android スマートフォン / Linux）

- 通信は `dio`、画面遷移は `go_router` を使います。ローカルキャッシュはアプリのデータディレクトリにファイルと JSON で持ち、SQLite は使いません。
- 描画は背景画像と `CustomPainter` の注釈オーバーレイで、Web と同じ座標系を使います。筆圧が取れる端末では線幅に反映します。
- ローカルキャッシュは `books/<book_id>/` に置きます。`book.json`（書誌、原本ハッシュ、ページ ETag、キャッシュ幅、オフライン保存フラグ）、`pages/<page>@<etag>@<width>.<ext>`、`text/<page>.json`、`outline.json`、`annotations/snapshot.json`、`ops-queue.json` を持ちます。
- 背景ページ画像はサーバー描画を端末幅に合わせた解像度で保存し、不変キーで再利用します。初回閲覧時に現在ページと前後数ページを先読みし、オフライン保存した冊は全ページを取得します。
- オフライン保存した冊は削除するまで残し、自動キャッシュは容量上限で古い順に捨てます。設定画面に使用容量、冊ごとの削除、同期待ち件数を出します。
- オフラインでできることとできないことは PWA と同じです。起動時はローカルから即時に表示し、裏で同期します。操作キューは一時ファイルに書いてから rename し、再起動しても残します。同期は同じ操作プロトコルを使います。
- ログインはユーザー名＋パスワードのフォームとパスキーです。初回はパスワードでログインし、パスキーを登録したら以降はパスキーを使います。Android は Credential Manager を使い、アプリ連携用に `assetlinks.json` を配信します。Linux はシステムのブラウザでログインし、PKCE とループバックでセッションを受け取ります。パスキーの登録と削除は Web UI で行います。セッションは端末の安全なストレージに保存します。
- Linux 版は同じコードを使い、キーボードショートカットとウィンドウサイズへの追従を加えます。

## 14. デプロイ

```yaml
services:
  tailscale:
    image: tailscale/tailscale:latest
    hostname: library
    cap_add: [NET_ADMIN, NET_RAW]
    environment:
      - TS_STATE_DIR=/var/lib/tailscale
      - TS_SERVE_CONFIG=/config/serve.json
      - TS_AUTHKEY=${TS_AUTHKEY:-}
    volumes:
      - ./tailscale_state:/var/lib/tailscale
      - ./serve.json:/config/serve.json:ro
      - run-edge:/run/library
      - /dev/net/tun:/dev/net/tun

  caddy:
    image: caddy:2-alpine   # 実装時にタグを固定する
    network_mode: service:tailscale
    depends_on: [tailscale]
    volumes:
      - ./Caddyfile:/etc/caddy/Caddyfile:ro
    restart: unless-stopped

  app:
    build: ./server
    network_mode: none
    depends_on:
      db:
        condition: service_healthy
      storage:
        condition: service_started
    environment:
      - LIBRARY_RP_ID=${LIBRARY_RP_ID}
      - LIBRARY_ORIGIN=${LIBRARY_ORIGIN}
      - LIBRARY_USERNAME=${LIBRARY_USERNAME}
      - LIBRARY_PASSWORD_HASH=${LIBRARY_PASSWORD_HASH}
      - DATABASE_DSN=host=/var/run/postgresql user=library dbname=library sslmode=disable
      - LISTEN_UDS=/run/library/app.sock
      - LIBRARY_CACHE=/var/cache/library
      - S3_SOCKET=/run/storage/s3.sock
      - S3_REGION=library
      - S3_BUCKET=library
      - S3_ACCESS_KEY=${S3_ACCESS_KEY}
      - S3_SECRET_KEY=${S3_SECRET_KEY}
    volumes:
      - run-edge:/run/library
      - pg-socket:/var/run/postgresql
      - storage-socket:/run/storage
      - app-cache:/var/cache/library

  db:
    image: groonga/pgroonga:latest   # 実装時にバージョンタグを固定する
    network_mode: none
    command:
      - postgres
      - -c
      - listen_addresses=
      - -c
      - unix_socket_directories=/var/run/postgresql
    environment:
      - POSTGRES_DB=library
      - POSTGRES_USER=library
      - POSTGRES_HOST_AUTH_METHOD=trust
    volumes:
      - pg-data:/var/lib/postgresql/data
      - pg-socket:/var/run/postgresql
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U library -d library -h /var/run/postgresql"]
      interval: 5s
      timeout: 3s
      retries: 10

  storage:
    image: ghcr.io/versity/versitygw:v1.12.0
    network_mode: none
    environment:
      ROOT_ACCESS_KEY: ${S3_ACCESS_KEY}
      ROOT_SECRET_KEY: ${S3_SECRET_KEY}
      VGW_REGION: library
      VGW_PORT: /run/storage/s3.sock
      VGW_BACKEND: posix
      VGW_BACKEND_ARG: /data
      VGW_FSYNC: "true"
    volumes:
      - storage-data:/data
      - storage-socket:/run/storage
    restart: unless-stopped

volumes:
  pg-data:
  storage-data:
  app-cache:
  run-edge:
  pg-socket:
  storage-socket:
```

`serve.json` は 443 を UDS のアプリへ転送します。

```json
{
  "TCP": { "443": { "HTTPS": true } },
  "Web": {
    "${TS_CERT_DOMAIN}:443": {
      "Handlers": { "/": { "Proxy": "unix:/run/library/app.sock" } }
    }
  }
}
```

`LIBRARY_RP_ID` は tailnet のホスト名、`LIBRARY_ORIGIN` はその `https://` URL を設定します。DB は TCP を待ち受けず、UDS とソケット置き場の権限だけで保護します。

Caddy は tailscale のネットワーク名前空間で 80 番だけを待ち受け、HTTPS へリダイレクトします。

```
{
  auto_https off
}
:80 {
  redir https://{host}{uri} permanent
}
```

- `caddy` だけが `network_mode: service:tailscale` です。`app`、`db`、`storage` は `network_mode: none` で、共有ボリューム上の UDS だけで通信します。
- 外部ネットワークを持つのは `tailscale` だけで、`tailscale` がインターネットと tailnet に接続します。Caddy はその名前空間で 80 番を待つだけで、外向き通信はしません。
- UDS の置き場は共有ボリュームです。ソケットとディレクトリの所有グループを `group_add` などで揃え、起動時は残ったソケットファイルを消してから bind します。
- DB とストレージのポートはどこにも公開しません。
- ストレージのボリュームは xattr を保持できるファイルシステム上に置きます。コンテナは非 root で動かし、ボリュームの所有者をその UID に合わせます。
- バックアップは `pg_dump` とストレージボリュームの xattr 付きコピーで取ります。`app-cache` は再生成できるので対象外です。

## 15. セキュリティ

- 外部ネットワークを持つのは `tailscale` と、その名前空間を共有する Caddy だけです。`app`、`db`、`storage` は `network_mode: none` で、共有ボリューム上の UDS でのみ通信します。ホストのポートは公開しません。
- UDS のディレクトリとソケットは共有グループに絞り、ほかのユーザーから開けないようにします。Caddy は tailscale の名前空間で 80 番だけを待ち受けます。
- パスワードは平文で保存しません。ユーザー名と Argon2id ハッシュだけを `.env` に置き、DB には持ちません。パスキーは公開鍵と署名カウンタ、セッションとエージェント用トークンは SHA-256 ハッシュを保存し、平文のトークンやパスワードを DB・ログ・エラー本文に出しません。
- パスキーが1つ以上ある間はパスワードログインを無効にします。戻すときはホストの CLI でパスキーとセッションを全削除します。ログイン試行はレート制限し、チャレンジは1回限りにします。
- 人間の操作はユーザー名＋パスワードまたはパスキーでログインしたセッションだけで行い、エージェント用トークンからは承認できません。セッション Cookie は HttpOnly・Secure・SameSite とし、状態変更は Origin を検査します。
- DB は UDS のみで TCP を待ち受けず、パスワードを持ちません。ソケット置き場は `app` と `db` だけがマウントし、共有グループで権限を絞ります。
- S3 のルートキーはサービス間の資格情報で、ユーザーのパスワードではありません。`.env` は 0600 で管理し、DB には保存しません。
- 承認と実行の履歴は `audit_log` に残します。
- オブジェクトストレージも公開せず、root のアクセスキーは `app` にだけ渡します。読み書きは S3 経由に統一し、ファイルシステムを外から直接書き換えません。
- アップロードと ZIP 展開にはサイズ上限を設け、`../` を含むエントリを拒否します。ファイル種別は中身で判定し、アップロードしたファイル名は表示にだけ使います。未完了のアップロードは期限切れで消します。
- `.goodnotes` のページ解析で例外が出たページはスキップし、取り込み全体は止めません。

## 16. ライセンス

UniPDF が AGPL-3.0 なので、リポジトリは AGPL-3.0 で公開します。Web/PWA と Flutter のコードも同じリポジトリに置き、同じライセンスとします。VersityGW（Apache-2.0）と PGroonga は独立したコンテナで動く別プログラムです。

## 17. 検証項目

実装の初期に次の項目を確認します。

- UniPDF で日本語フォントの埋め込み、透明度付きのストローク、TOC の書き込み、ページ結合が意図どおり動くか。
- `.goodnotes` 解析の Go 移植が既存の形式調査の結果と一致するか。既存ツールの出力をテスト用の期待値にして照合する。
- PGroonga で日本語のフレーズ検索、全角と半角の統一、空白を無視した一致が期待どおり動くか。`国 会 中 心 立 法 の 原 則` のような既存テストの入力で確認する。
- MCP のツール名、レスポンス項目、`viewer_url` が既存の蔵書検索 MCP と互換か。
- 数百ページの `.goodnotes` の取り込み時間とメモリ使用量を確認する。
- iPad Safari と Apple Pencil で、手を置いた状態での誤描画、長いストロークのフレーム落ち、体感の遅延を測る。どこまで快適にできるかは実機の結果を見て詰める。
- ストレージのファイルシステムで xattr が使え、VersityGW の起動時検査を通るか。ext4 なら `ea_inode`、あるいは XFS か Btrfs を使う。
- `VGW_FSYNC=true` で書き込みが永続化されてから応答するか。
- 数百 MB の PDF をマルチパートで置き、パート情報の xattr が上限に収まるか。
- `rsync -aX` などでストレージを別ボリュームに複製し、ETag や Content-Type が保たれるか。`pg_dump` と合わせた復元手順を確かめる。
- tailscale serve が 443 を `unix:/run/library/app.sock` へ転送し、Caddy が 80 から 443 へリダイレクトするか。
- `app`、`db`、`storage` が `network_mode: none` のまま UDS で DB と S3 に接続できるか。コンテナ再起動後に残ったソケットを掃除して bind できるか。
- UDS のディレクトリとソケットのパーミッションが共有グループで揃い、別 UID のコンテナから接続できるか。
- パスキーの初回登録、ログイン、追加登録、失効が iPad PWA と Android、Linux の各経路で通るか。登録後にパスワードログインが無効になるか。CLI でパスキーを消すとパスワードに戻るか。
- DB とログに平文のパスワード、セッショントークン、エージェント用トークンが残らないか。
- `.env` に平文のパスワードが無く、Argon2id ハッシュだけで認証できるか。未設定で起動が止まるか。パスワードマネージャがログインフォームを認識するか。
- 保存済みの冊を機内モードで開き、ページをめくり、注釈を書いて同期できるか。再起動後も未同期キューが残り、オンライン復帰で二重登録されずに反映されるか。
- ページ画像を一度取得した冊を再度開いたとき、背景画像を再取得しないか。容量上限とオフライン保存の削除が効くか。
- スキャン本 ZIP の正常系（JPEG / PNG、OCR あり・なし、目次あり）と、破損・パストラバーサル・巨大展開の拒否を確かめる。
- OCR テキストを修正すると `search_text` と検索結果が更新され、`words` を渡さなかったページのヒット矩形はページ単位に落ちること。古い `revision` での更新が競合として拒否されること。履歴から元に戻せること。
- MCP の `update_document_text` が、ページ数にかかわらずドキュメント単位の承認依頼1件になり、承認後に複数ページが一括で反映されること。どれかのページの `revision` が古いと依頼全体が失敗すること。
- 大容量の `.goodnotes` を分割アップロードし、途中で止めて再開でき、メタデータとフォルダを指定して取り込めるか。MCP の `create_upload` と `import_document` でも同じ流れが通るか。
- アップロードと取込の完了後に一時ファイルと受領したファイルが消え、背景 PDF やページ画像が `assets/` に残るか。PDF の背景を画像に焼き直していないか。
- 元の `.pdf` / `.goodnotes` / ZIP が無い状態でも、取り込み済みの本を閲覧・検索・注釈・PDF 書き出しできるか。
- `groonga/pgroonga` のバージョンタグを固定できるか。

## 18. マイルストーン

1. **M1**: Go サーバーの骨格、PostgreSQL スキーマ、オブジェクトストレージ接続、UDS 配線と Tailscale/Caddy、ユーザー名＋パスワードのログインとパスキー登録、アップロード API とフォーム、`.goodnotes` / PDF / スキャン本 ZIP 取込、PGroonga 検索 API、PWA 閲覧
2. **M2**: 注釈モデルと操作ログ同期、ペン・マーカー・テキスト・消しゴム、PDF 書き出し（注釈あり・なし）、目次、OCR テキスト層の修正
3. **M3**: MCP ツール公開。読み取りツールと、承認付きの蔵書管理ツール、アップロードツール（`create_upload` / `import_document`）、テキスト層の修正（`update_document_text`）、Web UI の承認画面、エージェント用トークンの発行と失効
4. **M4**: Flutter（Android / Linux）。背景ページのローカルキャッシュ、オフライン保存、操作キュー同期
5. **M5**: PWA のオフライン保存とキャッシュ、バックアップ手順、回帰テスト

## 19. 非目標

- `.goodnotes` への書き出し
- PDF のページ追加と削除
- OCR エンジンの内蔵（スキャン本の OCR テキストは ZIP 内の `meta.json` で受け取る）
- 原本ファイルの長期保管とバックアップ（ユーザーが手元で行う）
- 監視フォルダの自動取込と、外部 URL からの取込
- EPUB や CBZ の読み込み
- 複数ユーザーと権限管理
- GoodNotes アプリとの同期
- パック形式ストロークの完全な再現
