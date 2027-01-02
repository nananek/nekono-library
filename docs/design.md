# nekono-library 設計書

- 状態: 第5版（2027-01-02）
- 対象: 電子書籍ライブラリアプリ `nekono-library`

## 1. 目的と非目標

nekono-library は、PDF・GoodNotes 6（`.goodnotes`）・スキャン本 ZIP を同じ蔵書として管理し、Web/PWA と Flutter から閲覧・注釈・検索・PDF 書き出しを行うための個人向けライブラリです。サーバーは Go の単一バイナリ、DB は PostgreSQL と PGroonga、オブジェクトストレージは VersityGW で構成し、Tailscale 内にだけ HTTPS 公開します。

現在の基本方針は次のとおりです。

- ページの背景はサーバーに保存した画像を使います。表示用の幅違い画像は API が保存済み画像から生成します。
- PDF と `.goodnotes` 内 PDF は取り込み時にページ画像へ変換し、元 PDF は保存しません。ページ画像の画素寸法は PDF のページメタデータと埋め込み画像から決めます。
- 旧形式の PDF 背景（`pages.bg_ref.kind == "pdf"`）は非対応です。画面で削除と再取り込みを案内します。
- 各端末はページ画像・本文・目次・注釈をキャッシュし、オフライン閲覧と注釈同期を行います。
- 書き出しは PDF のみとし、`.goodnotes` への書き戻しは行いません。PDF 書き出しはページ背景に注釈を重ねる形で行います。

非目標は次のとおりです。

- `.goodnotes` への書き出し、PDF のページ追加・削除、EPUB/CBZ の読み込み
- ユーザーが手元に置く元ファイルの長期保管とバックアップ
- 監視フォルダの自動取り込み、外部 URL からの取り込み
- 複数ユーザーと権限管理、GoodNotes アプリとの同期
- OCR エンジンの内蔵（スキャン本の OCR テキストはパッケージが持つ）

## 2. 構成

```
[Web UI / iPad PWA / Pixel 10a]  [Flutter]  [MCP client]
                | HTTPS (tailnet)
                v
+-- tailscale ------------------------------------------------+
|  443: TLS terminate -> unix:/run/library/app.sock           |
|  redirect-https: :80 -> https:// (same network namespace)   |
+----------------+--------------------------------------------+
                 | UDS (run-edge volume)
                 v
   app: Go single binary (network_mode: none)
        REST API / SSE / embedded PWA / job worker
        | UDS                          | UDS
        v                              v
   db: PostgreSQL + PGroonga      storage: VersityGW (POSIX + xattr)
   /var/run/postgresql            /run/storage/s3.sock
   (network_mode: none)           (network_mode: none)

   local volume: app-cache/ (derived page images, rebuildable)
```

- コンテナは `app`、`db`、`storage`、`tailscale`、`redirect-https` です。`app`・`db`・`storage` は `network_mode: none` で、共有ボリューム上の UDS だけを使います。`redirect-https` は `tailscale` のネットワーク名前空間を共有し、HTTP 80 を HTTPS へリダイレクトします。
- `app` は HTTP/1.1 の JSON REST、Server-Sent Events（進捗・承認状態）、バイナリ配信を提供します。gRPC と WebSocket は使いません。
- ジョブワーカーは `app` 内の goroutine が `jobs` 表を `FOR UPDATE SKIP LOCKED` で取得して処理します。負荷が増えた場合は別コンテナへ分離できます。処理中のジョブは worker が専用接続の advisory lock を保持し、`RecoverJobs` は `running` ジョブごとにロックが取得できるか確認して、処理者が落ちてロックが解放されたジョブだけを `pending` へ戻します。別プロセスの生きた worker が処理中のジョブは戻しません。`RecoverJobs` の呼び出しは `WorkerCount` に関係なくプロセス開始時に1回だけで、各 worker の `Start` からは呼びません。
- ページ画像 API は保存済み画像を要求幅の JPEG に縮小して `app-cache/pages` と `app-cache/thumbs` に置きます。返すのは背景画像だけで、注釈はクライアントが重ねます。常設の PDF キャッシュは持ちません。ページ画像のリサイズは `GOMAXPROCS` の半分（最低1）の同時実行に制限し、枠待ちの間も `r.Context().Err()` を確認して、切断済みの要求は描画せずに返します。クライアント切断時は `r.Context().Err()` を描画前・画像読込後・描画後・キャッシュ書き込み前に確認し、キャンセルされた要求ではキャッシュを書きません。高画質ページのキャッシュはページ表示が安定した取得からだけ生成します。
- 技術選定: Go、`pgx/v5`、PGroonga、VersityGW、組み込み SQL マイグレーション。PDF 処理は `pdfcpu`（構造・目次・抽出・結合・画像からの PDF 生成）、`ledongthuc/pdf`（座標付きテキスト）、`go-fitz`/MuPDF（ページ描画）を使います。画像処理は Go 標準の `image` と `golang.org/x/image` を使います。
- ライセンスは AGPL-3.0 です。VersityGW と PGroonga は独立コンテナの別プログラムです。

## 3. 認証・認可

- ユーザーはオーナー1人です。`LIBRARY_USERNAME` と `LIBRARY_PASSWORD_HASH`（Argon2id PHC）を環境変数で渡し、未設定・不正なら起動しません。平文パスワードは保存もログ出力もしません。
- ログインはユーザー名＋パスワードのフォーム（`username` / `password`、適切な `autocomplete`）で始めます。パスキーを1つ以上登録するとパスワードログインを無効にし、パスキーを必須にします。
- パスキーは WebAuthn で登録します。RP ID と Origin は tailnet のホスト名と HTTPS URL です。サーバーは credential_id、公開鍵、署名カウンタ、トランスポート、バックアップ状態、ラベルだけを保存し、秘密鍵は端末に置きます。
- パスキーを失った場合は CLI `library-server auth clear-passkeys` で全パスキーとセッションを削除し、パスワードログインへ戻します。
- チャレンジは 32 バイト乱数・有効期限5分・1回限りです。期限切れは `expires_at <= now` とし、DB の有効判定（`expires_at > now`）とサービス側の判定・掃除条件を揃えます。セッションは 256 ビット乱数のトークンで、DB には SHA-256 ハッシュだけを保存します。Web/PWA には HttpOnly・Secure・SameSite=Lax の Cookie、Flutter には端末の安全なストレージを使います。有効期限は30日で、端末ごとに失効できます。
- ログイン試行はインメモリのレート制限で、パスワード用とパスキー用は別インスタンスに分けます。パスワードログインはクライアント送信元IPとユーザー名の組ごとに15分で10回まで（ユーザー名は最大256バイト、オーナー名以外はキーを作らず、パスキー登録済みならレート制限を消費せずパスキー必須を返す）、パスキー検証は有効なチャレンジを消費した後に `challenge_id` ごとに15分で10回までと送信元IPごとに15分で10回まで、`login/options` は送信元IPごとに15分で60回までです。未認証の不正な `challenge_id` はカウンタを消費しないため、第三者が検証要求を送ってもオーナーの正当なログインやパスワードの制限を締め出しません。
- パスワードとパスキーのレート制限キーは SHA-256 の固定長ダイジェストで保持し、各インスタンスのキー数は最大4096件です。掃除はバックグラウンドタイマーではなく `Allow` 呼び出し時にウィンドウ経過分を削除し、上限到達時は期限切れを掃除してからウィンドウ内で上限に達していない有効キーの中の最古を追い出します。上限に達しているキーは有効な制限を維持するため追い出し対象にしません。全キーが飽和して追い出し対象がない場合は、キー単位の有界なオーバーフロー枠（通常エントリと同じ上限・ウィンドウ、キー数は通常エントリと同数まで）で新規キーを計数し、上限超過やオーバーフロー枠の満杯時は拒否します（fail-open しません）。オーバーフロー中の試行は Reset で削除し、通常エントリへ空きができた場合は同じキーのオーバーフロー試行を引き継ぎます。
- クライアント送信元IPは TCP では `RemoteAddr` のホスト部（エフェメラルポートを含めない）を使います。`app` は UDS のみを待ち受け、tailscale serve サイドカーが `run-edge` ボリューム経由で転送する構成です。信頼境界はこのローカル Unix ソケット接続（`RemoteAddr` が `@` など）に限り、その場合だけ `X-Forwarded-For` の末尾（信頼できるプロキシが付与したクライアントIP）または `X-Real-IP` を採用します。TCP 接続や不正なヘッダ値の転送ヘッダは無視します。
- 期限切れの `auth_challenges` と `sessions` 行は、ジョブワーカーの起動時と10分ごとのクリーンアップで削除します。
- エージェント用トークンは256ビット乱数で、発行時に一度だけ表示し、DB には SHA-256 ハッシュとスコープだけを保存します。REST の変更系と承認操作は呼べず、読み取りツール・管理ツールの提案・アップロードだけに使えます。
- エージェントの編集・削除・テキスト修正は `approvals` に承認依頼を作り、人間が承認してから1回だけ実行します。承認の有効期限は15分で、実行結果と却下は `audit_log` に残します。
- 状態変更リクエストは Origin を検査します。DB は UDS のみで TCP 待ち受けもパスワードも持ちません。

## 4. データモデル

ID は UUID、時刻は `timestamptz`、構造化データは `jsonb` です。

| テーブル | 要点 |
|---|---|
| `books` | 書誌。`source_kind` は pdf/goodnotes/images、`sha256` で重複を防ぎ、削除は `deleted_at` の論理削除。`cover_path` は表紙画像のキー |
| `folders` / `tags` / `book_tags` | 任意階層のフォルダとタグの多対多 |
| `pages` | ページ寸法（pt）、`bg_ref`（画像参照）、本文、検索用正規化文字列、単語 bbox、テキスト版数 |
| `page_text_revisions` | OCR テキスト層の履歴。初回取り込みと手修正を保持 |
| `elements` | 注釈の現在状態。ストローク・テキスト・画像、LWW メタデータ、描画順 `render_order` |
| `ops` | 追記専用の注釈操作ログ。`op_id` で冪等化し、クライアント同期のカーソルにする |
| `outlines` | 目次のツリー。DB の内容を PDF のしおりへ反映する |
| `jobs` / `uploads` | 取り込み・書き出しジョブ、分割アップロードセッション |
| `devices` | 注釈同期の端末識別と LWW のタイブレーク |
| `users` / `passkeys` / `sessions` / `auth_challenges` / `agent_tokens` | 認証情報。パスワード平文は持たない |
| `approvals` / `audit_log` | 承認依頼と実行・監査履歴 |

描画順は `elements.render_order` の昇順（同値なら `updated_at`、`elem_id` 順）です。取り込みは parsed.Elements の配列順をそのまま採番し、注釈追加の新規要素・再追加要素は同じページの最大値 + 1 で最前面に置き、既存要素の更新では順序を変えません。migration 006 は既存行を `book_id, page_idx` ごとに `updated_at ASC, elem_id ASC` の 1 始まりの `render_order` へ backfill します。注釈は PDF pt 座標（原点左上、y 下向き）で表します。GoodNotes 内部座標は 11/6 倍なので、ストローク点と frame は `pt = gn * 6 / 11` で変換し、y 反転は行いません。frame は要素種別ごとに読みます。画像など一般要素は field 2 の左上座標を優先し、field 2 が無い場合だけ field 3 の中心座標を `x - w/2, y - h/2` で左上へ補正します（goodnotes-test2 の field 1 画像では field 3 が中心座標です）。field 8 テキストボックスは field 2 が外側パディング込み枠、field 3 が内側テキスト枠の左上座標なので、field 3 をそのまま frame にします（field 3 が無ければ field 2）。型は `stroke`（ペン・マーカー）、`text`、`image` で、`image` は添付画像の blob を参照します。点は `[x, y, pressure?, tiltX?, tiltY?]` を持てます。`text` は `text`・`frame`・`font`（`sans`・`serif`・`rounded`。未指定・空は `sans`）・`font_size`（PDF pt）・`color`（RGBA 0〜1）・`align`（`left`・`center`・`right`）を持ちます。

- 編集は `POST /books/{id}/ops` へ `{op_id, page_idx, elem_id, kind: upsert|delete, element?, lww: {counter, hash}, device_id}` を送ります。`page_idx` は1始まりのページ番号です。
- 競合は要素単位の LWW で、`(counter, hash, device_id)` の順に勝者を決めます。同じ `op_id` の再送は重複として扱い、内容が違えば409です。
- クライアントは `GET /books/{id}/changes?since=<cursor>` で差分を取得し、ページ取得時の `annotation_cursor` と `element_lww` を起点に同期します。
- 消しゴムは要素の `delete` です。部分消しは行いません。

## 5. ストレージ

S3 互換ストレージのバケットは `library` の1つで、DB にはキーだけを保存します。キーは ASCII の固定形だけを使い、`..` や末尾スラッシュを拒否します。

| キー | 内容 |
|---|---|
| `assets/<sha256>` | ページ画像（PDF・`.goodnotes` 内 PDF の変換画像、添付画像、スキャン本のページ画像）と画像注釈のアップロード画像 |
| `exports/<job-id>.pdf` | PDF 書き出し結果。7日経過後に定期ジョブで削除 |
| `uploads/<upload-id>` | 完成したアップロードの一時オブジェクト（旧マルチパート変換時のベースも兼ねる） |
| `uploads/<upload-id>.v-<version>` | アップロード中のバージョン付き一時チャンク。DB の参照と SHA-256 を確定してからポインタを切り替え、不要になったキーは回収キュー経由で削除する |
| `uploads/<upload-id>.v-final` | 完成検証済みオブジェクトの一時キー。receipt を DB に記録してからこのキーと `uploads/<upload-id>` へ書き、再実行時は receipt の digest を検証して再利用する |

- 取り込んだ元ファイル（PDF、`.goodnotes`、スキャン本 ZIP）と PDF チャンクは処理後に削除し、サーバーに保存しません。重複判定用に `books.sha256` だけを残します。
- 蔵書を削除すると、その本だけが参照していたアセットを参照確認のうえ削除します。他ページ・他書籍・表紙から参照されているアセットは残します。旧形式の PDF 背景本を削除した場合も元 PDF アセットを同じ手順で削除します。
- 表示用の派生画像はオブジェクトストレージに置かず、再生成可能な `app-cache` に書きます。バックアップ対象は DB と `assets/`・`exports/` を含むストレージボリュームで、`app-cache` は対象外です。
- ストレージのファイルシステムはユーザー xattr に対応している必要があります（XFS、Btrfs、`ea_inode` 有効の ext4）。`VGW_FSYNC=true` で書き込みを永続化し、読み書きは S3 経由に統一します。直接ファイルを変更すると ETag などの xattr が古くなります。
- バックアップは xattr を保持する `rsync -aX`、`tar --xattrs`、スナップショットのいずれかで取ります。復元手順は README のバックアップ節に記載し、ETag と Content-Type が残ることは手動で確認します（自動テストは未整備です）。
- 分割アップロードのパート情報も xattr に入るため、1パートは約16MBに抑えます。UDS 接続は `S3_SOCKET` を使い、TCP は使いません。

## 6. 取り込み

### 6.1 アップロードと保存

監視フォルダは置かず、UI のアップロード（ドラッグ＆ドロップとメタデータ入力）または MCP のアップロードツールから受け取ります。

1. `POST /uploads` で `{filename, size, sha256?}` を送り、`{upload_id, chunk_size, expires_at}` を受け取ります。
2. `PUT /uploads/{id}?offset=N` で分割送信します。パスの upload ID は UUID として正規化し、同一 upload の PUT・完成・削除・期限切れ回収は正規化 UUID をキーにした upload 単位のロックと upload 行の行ロックで直列化します。チャンクは `uploads/<id>.v-<version>` に書き、サイズ・オフセット・SHA-256・参照キーを DB のトランザクションで記録してからそのパートの参照を切り替えます。置き換え前のキーは同じトランザクションで回収キューに入れ、worker が削除を再試行します。旧マルチパート形式の upload は、任意オフセットへ切り替える前に `finalizing` 状態を永続化してから既存パートをベースオブジェクトへ変換します。migration 005 より前に作られた staged upload（`mode='legacy_staged'`）は検証可能なパート参照と digest を持たないため、PUT と complete を `409` で拒否して再送を求めます。
3. `POST /uploads/{id}/complete` にメタデータ（`title?`、`author?`、`folder_id?`/`folder_path?`、`tags?`）を付けて取り込みジョブを積みます。complete は upload 行をロックした同じトランザクションで、パートの区間が 0 から宣言サイズまで隙間なく覆っていること（同じオフセットへの短い再送で生じた穴も拒否）と全パートの SHA-256 の存在を検証して `completing` へ遷移します。続いて各パート・チャンクの実バイト列の SHA-256 とベースのダイジェストを検証し、完成オブジェクトを組み立てます。検証済みの全体 digest は receipt として DB に記録し、`uploads/<id>.v-final` と `uploads/<id>` の順に書き出します。確定時は upload 行を再度ロックし、`completing` の状態と receipt の整合を確認してからジョブ作成と `completed` への遷移を同じトランザクションで行い、`completed_at` を記録します。最後の書き出し後に失敗しても、再実行時は receipt と `v-final` または完成オブジェクトの digest を検証して冪等に確定できます。途中で失敗・キャンセルしても `completing` のまま再実行でき、マルチパートが消費済みでも完成オブジェクトを検査して続行します。digest 不一致は `409 incomplete_upload` とし、旧マルチパートの完成後に不一致が見つかった場合はベースを保持した staged モードへ戻して修復できるようにします。旧パートに SHA-256 が無い場合は `409 incomplete_upload` で拒否します。
4. ファイル種別は拡張子ではなく中身で判定します（PDF、`.goodnotes` の ZIP、ルートに `meta.json` を持つスキャン本 ZIP）。重複する `sha256` は既存書籍を返します。
5. 取り込みを始めるときは upload 行のロック下で `completed` から `importing` へ遷移し、`importing_at` を更新します。取り込み中は `importing_at` が新しい有効な行として保護し、完了処理と削除処理は従来どおり upload ロックを取って直列化します。取り込みに成功したらアップロード行と一時オブジェクトを削除します。DELETE や期限切れ回収も同じロックを取り、行の削除と全関連オブジェクトの回収キュー登録を同じトランザクションで行ってから blob を削除します。旧 S3 マルチパートの abort 対象は削除時には回収キューへ、部品が無いまま staged へ変換するときは `upload_multipart_aborts` へ `object_key` と `multipart_id` を状態遷移と同じトランザクションで記録し、削除失敗や abort 失敗は worker が再試行します。完了処理と削除・回収が競合しても、削除後に完成オブジェクトが再作成されることはありません。取り込みに入らず残った `completed` や、途中でワーカーが落ちた `importing` は、`completed_at`（importing は `importing_at`）から24時間経過したものを定期ジョブが行とオブジェクトごと回収します。取り込み中の `importing` 行は `importing_at` が新しい間は消しません。失敗時は書誌を作らず、24時間を過ぎた未完了アップロードも定期ジョブで削除します。取り込みワーカーは PDF のときだけ一時ファイル全体をメモリへ読み込み、`.goodnotes` とスキャン本 ZIP は一時ファイルを ZIP リーダーで読むため、4 GiB 級のアップロードでも全量をメモリに載せません。

Web/PWA はファイル選択・ドラッグ＆ドロップからメタデータ入力、進捗、一時停止・再開、キャンセルを表示します。失敗後の再試行では未完了の upload セッションを破棄し、一時停止状態を解除して新しいセッションでオフセットを 0 に戻して先頭から送り直します。モーダルを閉じた後に完了した非同期処理は DOM を更新しません。Flutter はファイル選択と共有メニューから同じ API を使います。

### 6.2 PDF

- 書誌、ページ寸法、テキスト層（座標付き）、単語 bbox、目次を読みます。
- 全ページを画像へ変換し、`assets/<sha256>` にページ画像として保存します。`pages.bg_ref` は `kind: "image"` と `object_key` に加え、`width_px`・`height_px`・`dpi`・`image_source` を持ちます。元 PDF は保存しません。
- ページ画像の寸法は固定 DPI ではなく、ページごとのメタデータを尊重します。MediaBox/CropBox、UserUnit、Rotate を読み、クロップ・回転・単位換算を反映して縦横比を保ちます。
- ページが1枚の埋め込み画像でページを覆っている場合（スキャンなど）は、埋め込み画像の元の画素寸法と形式を尊重して抽出します。JPEG は再エンコードせず元バイトを保存し、PNG も再サンプリングしません。回転がある場合だけ回転を適用します。少数のロゴなど小さい画像は対象外とし、通常の描画へフォールバックします。
- ベクター・複合ページには固有 DPI がないため、ページ寸法から画素寸法を計算します。DPI 情報がない場合のフォールバックは 300dpi 相当ですが、通常ページを固定値へ縮小しません。極端な大寸法だけはメモリ保護のため上限（最大辺 12000px、総画素 1 億）を設けます。
- 出力画像は JPEG（描画時 quality 90）または PNG とし、ページ画像の画素寸法と DPI を `bg_ref` に残します。取り込み時の画像検出・デコードは JPEG・PNG・WebP に対応し、WebP は元の画素寸法と形式のまま保存します。
- テキストのないスキャン PDF は本文を空にし、OCR は行いません。必要になったら後段のジョブとして追加できる形にします。

### 6.3 `.goodnotes`

`index.events.pb` からタイトル、ページ順、ページ寸法、背景参照、目次を読み、背景の PDF チャンクはページごとに画像化して `assets/<sha256>` へ保存します。元の PDF チャンクは保存しません。添付画像は元の画素寸法と形式のまま保存します。本文は PDF のテキスト層、`search/` の手書き認識、テキストボックスの RTF を合わせて作ります。RTF は `fonttbl` の `fcharset` とフォント名を読み、現在の `\fN` を追跡して、連続する `\'HH` を charset 128 なら cp932（Shift_JIS）、0/1 なら cp1252、77 なら MacRoman などとしてデコードします。charset が欠落・未知の場合は同じ font の本文を文書全体でまとめ、UTF-8 妥当性、cp932・EUC-JP・cp1252・GBK・Big5 などのデコード結果を文字種と置換・制御文字でスコアリングします。低確信度なら警告ログを残してバイト値を置換で潰さず保持します。`\uN` は 16 ビットの UTF-16 コード単位として扱い、サロゲートペアを結合し、孤児は置換文字にします。`\*` の無視対象グループや色テーブルなどの destination は本文へ出しません。テキストボックスのスタイルは `\fsN` を N/2 pt の GoodNotes 寸法として 6/11 を掛けた値を `font_size` にし、field 10 は余白値なので使いません。`\fs` が無い場合だけ field 27 を半ポイント値として使い、それも無ければ GoodNotes の既定 12pt を使います。前景色は `\colortbl` と現在の `\cfN` から RGB 0〜255 を 0〜1 に変換し alpha 1 で読み、色指定が無ければ黒にします。field 4 はテキスト色に使いません。配置は `\ql`・`\qc`・`\qr` を left/center/right にし、`\qj` は left にします。フォント名が HiraMaru・Hiragino Maru・ヒラギノ丸・丸ゴ・Rounded などなら `rounded`、Mincho・HiraMin・Serif・Times・明朝などの明朝系なら `serif`、それ以外は `sans` にします。RTF に複数 run がある単一スタイル要素では、空白を除いた表示文字数が最も多い run のスタイルを採用し、同数なら先頭の run を採用します。注釈は `notes/` のストローク・画像・テキストボックスを取り込みます。GoodNotes 6 の新しいテキスト要素は field 21 のラッパー内の field 32 を読み、field 20.1 の外側左上、field 32.2 の内側サイズ、field 32.10 の余白（`[left, top, right, bottom]` と仮定。四辺同値の fixture では順序未確定）から内側テキスト枠 `[x + left, y + top, innerW, innerH]` を frame にします。field 21.2.1 は外側幅（`innerW + left + right`）で、内側幅が無い場合のフォールバックにだけ使います。field 8 テキストボックスは field 2 の外側枠ではなく field 3 の内側テキスト枠（左上座標）を frame にします。本文は field 32.1.2 の `bv41`（LZ4、展開後は repeated field 1 のラン）を伸長し、フォント名とサイズは同一スタイルを集計したうえで表示文字数が最大のスタイルを採用します（同数なら先頭）。LZ4 展開は試行前に宣言サイズを課金し、1 要素 1 MiB・アーカイブ全体 8 MiB・要素数 4096 を上限とします。要素数はテキスト要素と生成 marker の合計で、marker 超過時は残りを省略して警告を残します。不正ヘッダは割り当て前に拒否し、入れ子メッセージは各 64 フィールドまでに制限、超過時は要素をスキップして警告を残します。field 32 には配置の実フィールドがないため align は常に left として扱います。文字色はラン style の field 3（RGBA、未指定は黒）を text 要素の `color` に反映します。field 5 はテキストに付いたマーカー色 RGBA で、field 5 があるランを含むテキスト要素はマーカーを既存の stroke 契約（`tool: "marker"`、色 = field 5、横線2点）の別要素としてテキストの直前に生成し、テキスト要素側にマーカー書式は持たせません。マーカー範囲は text の内側 frame の左上を起点に、前後空白を除いた表示テキスト上のラン文字範囲から、text が実際に描画される単一の `font_size` を基準にした文字幅の概算（CJK・全角 = 1em、ASCII など ≈ 0.5em、空白 ≈ 0.3em、改行・タブ = 0）を算出します。改行と frame 幅での自動折り返しはビューアの `wrapText` と同様に行を分割し、行ごとに x1/x2 と y を計算して行ごとの marker stroke を生成します。内側 frame の右端を超える部分は右端でクリップします。混在フォントサイズのランでは GoodNotes 実 PDF の帯（Test2 実測: 右端 507.8pt、内側枠右端 524.9pt）より短くなりますが、ビューア・PDF 書き出しが単一 `font_size` で描画する幅に合わせます。帯の太さは単一行では内側 frame の高さ、複数行では行送り `1.25 * font_size`（内側 frame 高さを上限）を基準にし、参考 PDF の塗り rounded rect（Test2 実測: 高さ 22.09pt、内側 frame 高さ 22.36pt）を丸キャップ横線で近似します。プロポーショナルフォントでは近似です。

### 6.4 スキャン本 ZIP

`meta.json` に `"format": "nekono-library-scan/1"` を持つ ZIP を `source_kind=images` として取り込みます。ページ画像（JPEG/PNG/WebP）、任意の OCR テキストと単語 bbox、目次を受け取り、画像は寸法・形式を変えずに `assets/<sha256>` へ保存します。EXIF の向きは取り込み時に正規化します。展開サイズ・エントリ数・パスの安全性を検証します。

詳細なパッケージ形式は [import-formats.md](import-formats.md) を参照してください。

### 6.5 旧形式の扱い

既存の `pages.bg_ref.kind == "pdf"` を持つ本は旧形式・非対応です。サーバーは互換変換を行わず、旧 PDF を読む経路も持ちません。

- ページ取得 API とページ画像 API は `409 Conflict`、コード `legacy_pdf_background`、メッセージ「旧形式の本です。削除して取り込み直してください」を返します。
- 一覧とビューアはこの案内を表示し、既存の削除操作で本を削除して再取り込みするよう導きます。削除時は元 PDF アセットも参照確認のうえ掃除します。
- 旧 PDF を読んでページ画像を生成する API 経路や常設 PDF キャッシュは持ちません。

## 7. 検索と OCR テキストの修正

- 検索用に `pages.search_text` を NFKC・大文字小文字統一・空白除去で正規化し、PGroonga に索引を張ります。`国 会 中 心` のような空白混じりでも `国会中心` に一致させます。
- 検索クエリも同じ規則で正規化します。正規化位置は対応表で元の本文位置へ戻し、`words` の bbox と突き合わせてスニペットとハイライト範囲を作ります。
- 既定の検索対象は全書籍の本文で、フォルダ、タグ、書籍 ID で絞り込めます。順位は PGroonga のスコアとページ順を合わせます。
- 手書き認識の行は `✍` を付けて区別し、`read_page_text` では `handwriting` として分けて返します。
- OCR テキスト層はページ単位 API と承認付き MCP ツールで修正できます。`pages.text` と `search_text` を更新し、背景画像は変更しません。修正前後は `page_text_revisions` に保存し、任意の版へ戻せます。単語 bbox を渡さない場合は無効化し、ヒット矩形をページ単位にします。
- ビューア内検索は開いている本だけを対象にし、`GET /api/v1/search` へ `q` と `doc_id`（または互換の `book_id`）を渡します。`limit` は既定20・最大100で、0以下と数値でない値は既定20、100超は100に丸めます。`offset` はページ単位のヒット列に対する0始まりの件数です。`limit` を超える場合は `has_more` が真の間、ビューアが `offset` を進めて取得します。
- 検索結果の `hits[]` は従来どおりページ単位で、先頭ヒットの `match_offset`・`match_len`・`snippet`・`word_boxes` を維持します。同じページ内の全ヒットは各ヒットの `occurrences[]` に同じ項目で列挙し、`total` は絞り込み条件に一致する全出現数、`has_more` は未取得のページ単位ヒットが残っているかを表します。`doc_id` または `book_id` を指定した検索はページ番号の昇順、同じページ内は本文の出現順に並べ、開いている本の前後移動がページ順に進むようにします。NFKC で1文字が複数文字へ展開される場合も、元テキスト上で同じ範囲へ戻る出現は1件として数えます。
- 検索クエリは SQL の `LIMIT`／`OFFSET` で取得ページを限定し、ヒット取得では要求ページ数より1件多く読んで `has_more` を決めます。総件数は最大500ページ・1ページ最大100出現・合計最大10000出現まで数え、上限で打ち切った場合は `total_truncated: true` を返します。`occurrences[]` も1ページ最大100件に制限し、検索トランザクションには5秒の `statement_timeout` と検索全体10秒のタイムアウトを設けます。
- `word_boxes` はヒット範囲と重なる単語の bbox を PDF pt で返し、単語 bbox を持たないページでは空にします。ビューアは `word_boxes` がある場合はその矩形を、無い場合はページ全体をハイライトします。

## 8. API と MCP の概要

REST は `/api/v1` 配下、MCP は `/mcp`（Streamable HTTP）です。エラーは `{"error": {"code", "message"}}` に統一します。パス・クエリ・本文の ID は入口で UUID として検証し、不正なパス ID は `404 not_found`、不正なクエリ・本文 ID は `400 invalid_request` を返して DB の uuid キャストへ到達させません。存在しないフォルダへの `PATCH /folders/{id}` や存在しない親・参照先フォルダ（アップロード完了メタデータの `folder_id` を含む）は `404 not_found`、同じ親に同名のフォルダを作成・改名・移動する操作は `409 folder_exists` にします。URL・API パス・公開 JSON・検索結果・MCP ツールのページ番号は1始まりです。内部の DB `pages.idx` と Go/JS の配列 index は0始まりで、変換は Go の `internal/model` にある `PageIndex` / `PageNumber` と `PageNumberFromIndex` / `PageIndexFromNumber`、JS の `pageNumberFromIndex` / `pageIndexFromNumber` / `viewerDocHash` に集約します。

| 領域 | 主な API |
|---|---|
| 蔵書 | `GET /books`、`GET/PATCH/DELETE /books/{id}` |
| ページ | `GET /books/{id}/pages/{n}`、`GET /books/{id}/pages/{n}/image?w=&v=`。画像は `Server-Timing` を返す |
| 画像アセット | `POST /books/{id}/assets`、`GET /books/{id}/assets/{sha256}`。認証必須で PNG/JPEG/WebP を最大 20MiB 受け付ける |
| テキスト | `PATCH /books/{id}/pages/{n}/text`、`GET .../text/revisions`、`POST .../text/restore` |
| 目次・注釈 | `GET/PUT /books/{id}/outline`、`POST /books/{id}/ops`、`GET /books/{id}/changes?since=` |
| フォルダ・タグ・検索 | `GET/POST/PATCH/DELETE /folders`、`GET /tags`、`GET /search?q=&doc_id=&limit=&offset=`（`total_truncated` を返す） |
| アップロード | `POST /uploads`、`PUT /uploads/{id}?offset=`、`POST /uploads/{id}/complete`、`DELETE /uploads/{id}` |
| 書き出し・ジョブ | `POST /books/{id}/exports`、`GET /jobs/{id}`、`GET /exports/{id}/file`、`GET /events` |
| 認証 | `/auth/password/login`、`/auth/passkeys/login/*`、`/auth/passkeys/register/*`、`/auth/me`、`/auth/logout`、`/auth/passkeys`、`/auth/sessions` |
| エージェント・承認 | `/agent-tokens`、`/approvals`、`/approvals/{id}/approve|deny`、`/mcp` |

MCP の読み取りツールは既存クライアント互換の名前と項目を使います（`list_notes`、`get_document_info`、`get_outline`、`read_page_text`、`read_page_annotations`、`search_notes`、`search_within_document`、`read_page_image`、`get_chunk_text`、`list_folders`、`list_tags`、`get_approval`）。ページを受け取るツールも1始まりのページ番号を使います。蔵書管理ツールは `create_upload`、`import_document`、`get_job`、`create_folder`、`update_folder`、`delete_folder`、`update_document`、`update_outline`、`update_document_text`、`delete_document` です。編集・削除系は承認依頼を作り、新規作成と取り込みは承認不要です。フォルダ削除は中身がある場合に `recursive: true` を要求します。

## 9. PWA・ビューア

- ビルド不要の ES モジュールを `go:embed` で配信します。画面遷移は `#/`、`#/lib/{folder}`、`#/doc/{id}/{page1}` のハッシュルートです。ハッシュの percent-encoding が不正な場合は `decodeURIComponent` の例外を握り潰し、viewer は生のセグメント、library はフォルダ指定なしとして扱います。`page1` は1始まりで、`#/doc/{id}`・不正値・0以下は1ページ目、総ページ数超過は最終ページへ正規化します。ページ表示確定時の URL 更新は `history.replaceState` を使い、連打やページ送りで履歴を増やしません。`?q=...` のクエリは保持します。
- 全体は明るいベージュ系のテーマで統一します。ビューアはページ画像、注釈キャンバス、折りたためる目次、ページナビ、注釈ツールバーで構成します。
- ブランド名は `nekono-library` に統一し、PWA マニフェスト・HTML のタイトル・Apple モバイル Web アプリ名で同じ名称を使います。マニフェストは日本語の説明、`lang: ja`、`start_url: /`、`scope: /`、`display: standalone`、背景色とテーマ色 `#f7f4ee` を持ちます。アイコンは `icon.svg`（any 用のマスター）、`icons/icon-192.png`・`icons/icon-512.png`（any）、`icons/icon-maskable-192.png`・`icons/icon-maskable-512.png`（maskable、全ベタ塗り背景でモチーフを80%セーフゾーン内に配置）、`icons/apple-touch-icon.png`（180×180、不透明背景、角丸なし）、`icons/favicon-32.png`・`icons/favicon-16.png` を置きます。サービスワーカーの precache 対象にマニフェストと全アイコンを含め、オフラインでもアイコンを表示します。
- ビューアのトップバーは一覧へ戻るボタン、開いている本を切り替えるタイトルメニュー、通知ボタンを持ちます。蔵書一覧・設定・ビューアのトップバー右上に通知一覧ボタンを置き、設定・ログアウトと並べます。ビューアのトップバー右端では通知ボタンの左に検索アイコンを置き、押すとビューア上部に検索バー（入力欄、件数表示、前後移動ボタン、閉じるボタン）を開きます。検索バーは開くまでレイアウトに参加せず、320/360/390px でも横にはみ出しません。
- ビューア内検索は入力から250msのデバウンスで実行し、対象は開いている本だけです。結果はページ昇順・本文出現順に並べ、件数欄は検索直後で未移動なら `N 件`、ヒット移動後は現在位置と総数を `i / N 件` の形で表示します。API の `total_truncated` が真のときは `100+ 件` のように `+` を付けて上限打ち切りを示します。Enter は次のヒット、Shift+Enter は前のヒット、Esc は検索を閉じます。前後移動は端まで来ると反対端へ戻ります。ヒットへ移動すると既存のページ遷移で該当ページを開き、`#search-highlights` を `#page-canvas-wrap` 内の独立したオーバーレイとして描画します。ページ画像や注釈キャンバスには混ぜず、PDF pt をページ寸法で割った百分率で配置するため、ズームとリサイズに追従します。同じページの他のヒットは薄い矩形、現在のヒットは濃い矩形と枠で強調し、`pointer-events` は無効にします。検索を閉じると取得中の要求を中断し、入力・結果・現在位置・ハイライトをすべて消します。オフライン時は「オフラインのため検索できません」、未認証時は再ログインを促す控えめなエラーを件数欄に表示します。
- 検索結果はメモリ内だけで扱い、localStorage や Cache Storage に保存しません。検索 API は `cache: 'no-store'` で取得し、サービスワーカーも `/api/` を扱わないため、検索応答はシェルキャッシュにもページキャッシュにも残りません。
- 通知パネルはネイティブ Popover の dialog として実装し、Escape・外側クリック・ボタン再クリックで閉じます。開閉時のフォーカスを管理し、モバイルでは画面幅を超えずスクロール内に収めます。パネルは実行中のキャッシュジョブの本タイトル、低/高画質、ページ進捗（n/m、進捗バー、%）、失敗数、状態をリアルタイム表示し、実行中の件数をバッジに示します。完了通知は残し、個別に閉じるか完了分をまとめて消せます。将来の MCP 承認依頼なども追加できる汎用通知モデルを持ちます。
- 注釈ツールバーはペン・マーカー・テキスト・画像・消しゴム・手のひらと、画像ファイル選択（`accept="image/png,image/jpeg,image/webp"` の hidden input）および貼り付けボタンを持ちます。ペンとマーカーは色・太さスロットを別々に持ちます。スロットは右クリック／長押しで編集し、localStorage に保存します。手のひらモードは描画せずパンします。初期ツールは手のひらです。色パレットと太さパレットはボタン間を 6〜8px 空けて選択リング・フォーカスリングが隣へ接しないようにし、モバイル幅でもツールバー内に収めます。ツールバーは既存のツールとページ操作を1行に収め、幅が足りない場合だけ折り返します。既存ボタンの位置は状態表示で動かしません。
- ページ送りは画像を表示できた時点でページ番号、入力欄、URL ハッシュを更新します。次ページ要求は `AbortController` で古い要求を中断し、連打でも1クリック1ページとして最終ページへ到達します。キーボード、スワイプ、ページバーの前後ボタンを使えます。メインスレッドが 150ms 以上止まった後、停止中に届いて復帰後に処理されたクリック・ページ送りキー・ページ番号変更は破棄し、復帰後にページが飛ばないようにします。低画質はキャッシュから即時表示し、高画質（`w=1600`）はページ表示が 180ms 落ち着いた後に現在ページだけを `fetch` と `AbortController` で取得して Blob URL にします。高画質ページが Cache Storage にあるページは低画質の取得・デコードと 180ms 待ちを省き、高画質を直接表示します。デコード済みの高画質画像はフル解像度のままページ単位の LRU キャッシュに保持し、戻ったページや行き過ぎたページを再取得・再デコードせずに表示します。連打中に開始しなかったページの高画質は要求せず、遷移で中断した取得はストリームリーダーをキャンセルして転送を止めます。遅れて完了した取得は世代番号で無視します。隣接ページの高画質先読みは行わず、低画質とページデータの先読みだけを行います。低画質取得は同一ページ・画質の同時要求を参照カウント付きで1本の `fetch` にまとめ、待機者が0になったら `AbortController` で要求を中止します。待機中の1件が中断されても他の待機者がいれば取得を続け、中断された経路ではキャッシュ書き込みや利用時刻の更新を行いません。`loadViewerPage` の早期 return では、現在の世代の要求だけが `loadingTargetPage` をクリアします。注釈キャンバスは同じ表示寸法なら `width`/`height` を再代入せず `clearRect` で描き直します。
- 高画質のデコード済み LRU キャッシュは `navigator.deviceMemory` が未定義の端末（iOS/iPadOS を含む）と 8GB 以上の端末では 24 ページ、16GB 以上では 28 ページを既定にし、明示値が 1GB 以下なら 6、2GB 以下なら 8、4GB 以下なら 12 ページに縮小します。上限バイト数はページ数×16MiB で、ページごとに `naturalWidth * naturalHeight * 4` の実デコード後バイト数を積算して上限超過時に古いページから解放します。表示中のページは解放対象から外し、ビューアを閉じる・別の本へ移る・`pagehide`・`visibilitychange (hidden)` で全解放します。`window.__nekonoHighResCache.stats()` で件数・バイト数・ヒット/ミス・デコード・追い出しを確認できます。
- 表示は全体表示と幅に合わせるを切り替えられます。拡大時はドラッグ／手のひらモードでパンでき、モバイルの2本指操作はピンチ拡大縮小と同時パンを行います。ペン選択中も2本指操作が優先されます。
- 画像注釈は `POST /api/v1/books/{id}/assets` で PNG/JPEG/WebP をアップロードして `assets/<sha256>` に保存し、`image` 要素（`attachment` と `frame`）として作成します。最大 20MiB で、magic とデコード結果で形式を検証します。配信は `GET /api/v1/books/{id}/assets/{sha256}` で認証付き・`immutable` キャッシュです。ビューアは `assets/<sha>` から読み込んで Canvas に実描画し、読み込み中と失敗時は既存の枠を表示します。画像はアスペクト比を保ってページの80%以内に中央配置し、複数ファイルや複数クリップボード画像は順にずらします。画像要素は既存の選択枠・移動・削除・取り消し・ops 同期を使います。貼り付けボタンは `navigator.clipboard.read()` の全 item から `image/png|image/jpeg|image/webp` を探し、無ければ `text/plain` を読み、使えない環境では `readText()` を試して、失敗時は案内を表示します。通常の `paste` イベントもビューア上で捕捉し、入力欄・インラインエディタ内では通常のペーストを妨げません。テキストの貼り付けは現在のフォント・サイズ・色（配置は左）で折り返し幅と高さを計算し、複数行と改行を保ってページ中央付近へ置きます。
- 注釈は Pointer Events で入力し、ペン・マーカー・テキスト・画像・消しゴムを提供します。筆圧と傾きを保存でき、ペン使用中の指入力を無視します。Apple Pencil や S Pen は `pointerType=pen` として届くため、最初のペン入力（ダウン・ムーブ・ホバー）でそのデバイスセッションをペン検出済みに切り替えます。汎用静電容量式ペンは指と同じ `pointerType=touch` で届き、区別できません。Canvas は確定層と描画中層の2枚に分け、確定時に1操作として送信します。テキストはインライン編集と選択枠・移動・削除を持ち、フォントは Noto Sans JP / Noto Serif JP / M PLUS Rounded 1c（`sans` / `serif` / `rounded`）を選べます。手のひらモードの指操作は直近のペン入力や残留ペン状態に左右されず、残留したペン操作を中断してからパンとスワイプを始めます。ツール切替時と `pointerup`・`pointercancel`・`lostpointercapture`・`blur`・`visibilitychange` でペン状態を解除します。2本指ピンチ用のタッチ追跡は `window` の capture で `pointerup`・`pointercancel`・`lostpointercapture` を受け、`blur`・`visibilitychange (hidden)`・ツール切替・ページ遷移でもクリアします。ペン入力中または直後のパームタッチはピンチ開始に使わず、1本指のタッチはピンチ状態にしません。
- ページ画像の Blob URL はビューアを閉じる・書籍を切り替える・デコード済み LRU から追い出す・`pagehide`／非表示になるときに解放します。中断した高画質取得のオブジェクト URL も取得完了時に解放します。
- 設定画面は「一般」「パスキー」「キャッシュ」「ライセンス表記」のタブを持ちます。タブは1行を維持して横スクロールし、選択タブを表示領域へスクロールします。「一般」タブにはテキストの既定フォントと「ペン使用時は指で描かない（スタイラス優先）」トグル（既定 ON、localStorage `nekono-stylus-priority` に保存）、アプリとサーバーのバージョン表示を置きます。トグルが ON のとき、ペン検出済みの端末セッションでは指（`pointerType=touch`）によるペン・マーカー・消しゴムの描画と消去、テキストの新規作成を無言で無視します。指は手のひらツールのパン・スワイプ、2本指のピンチ・パン、UI 操作、既存テキストの選択・移動に使えます。マウスは従来どおり描画できます。トグルが OFF なら指でも描画・消去できます。設定・プライバシーに必要なライセンス全文（Noto Sans JP / Noto Serif JP / M PLUS Rounded 1c の OFL 1.1 とアプリの AGPL-3.0）をライセンス表記タブに表示します。
- 「キャッシュ」タブには上限サイズ（既定 1024 MiB、1〜20480 MiB）、未使用削除日数（既定 30 日）、保存領域の推定、永続化リクエスト、本ごとの低画質/高画質キャッシュの削除、未使用削除、全削除を置き、疎通ベンチマークを一番下に置きます。ベンチマークは `/api/v1/version` の RTT 10回と、認証必須の `GET /api/v1/bench/payload?bytes=1048576` から 1MiB を3回取得（初回はウォームアップとして集計外）する計測を並べます。ペイロード取得は `ReadableStream` で TTFB と本文転送時間を分け、中央値・最小・最大と、本文転送の中央値から求めた転送速度を表示します。ページ画像の取得は「参考: ページ画像（レンダー込み）」として別枠に分け、回線速度の主指標には使いません。エンドポイントは最大 4MiB、`Cache-Control: no-store`、`application/octet-stream`、`Content-Length` 付きで、圧縮されにくい疑似ランダムデータを返し、ETag を付けません。
- 主要画面と通知パネル・モーダル・コンテクストメニューは 320/360/390px と Pixel 10a 相当（412×915 CSS px、DPR 2.625、Android 16 Chrome、縦横）で横はみ出しなく操作できます。コンテクストメニューは画面端で上・左へ反転し、最大高さをビューポート内に制限してスクロールできます。長押しでも同じメニューを開きます。
- サービスワーカーはアプリシェルを `nekono-shell-v10` にキャッシュし、ナビゲーション・`/index.html`・`.js`・`.css`・`.webmanifest` はオンライン時にネットワークから取得して成功時にキャッシュを更新します。オフライン時はキャッシュへフォールバックし、ナビゲーションは `/index.html` を返します。アイコン・フォントなどの静的ファイルはキャッシュ優先で配信します。install と activate では旧 `nekono-shell-*` だけを削除し、低画質・高画質ページキャッシュ `nekono-lowres-pages-v1` は保持します。ナビゲーションの `_v` キャッシュバスト用クエリはキャッシュキーから除いて保存し、`_v` 付きのキーと `_v` を除いたキーの両方へ応答を保存します。未実装の将来項目として全冊オフライン保存と承認画面を置きます。現在の実装はオフライン閲覧用の端末キャッシュ、目次・本文・注釈の同期、ビューア内検索、更新通知バナー（`X-App-Version` の不一致検知とリロード）を持ちます。検索結果はサービスワーカーや端末キャッシュに保存しません。

## 10. クライアントキャッシュ・更新検知・オフライン

- Cache Storage `nekono-lowres-pages-v1` に `/__page-cache/{bookId}/w=450/{page}`（低画質）と `/w=1600/{page}`（高画質）を保存します。メタデータは localStorage `nekono-lowres-cache-meta-v1`、設定は `nekono-lowres-cache-settings-v1` に置きます。
- ページ表示はキャッシュ優先で、ページ表示が落ち着いてから低画質の未取得ページをバックグラウンド取得します。自動のバックグラウンド取得は同時1件で進め、ページ読み込み中は待機し、実行中の取得も中断してページ表示が500ms落ち着いてから再開します。右クリック／メニューから手動で開始した低画質・高画質の全ページ取得は、ページ読み込み中も待機せず同時3件で進めます。高画質は容量確認ダイアログとキャンセル操作を持ちます。取得失敗はページ単位で継続し、進捗と結果は通知パネルへ表示します。
- Cache Storage とメタデータの更新は Web Locks API（`nekono-page-cache-sync-v1`）でタブ間排他し、非対応環境では localStorage ベースのフォールバックロックを使います。削除世代トークン `nekono-page-cache-generation-v1` を共有し、削除・全消去後に遅れて完了した書き込みを拒否します。
- ロック取得後にメモリ内メタデータを無効化して localStorage の最新値を読み直し、マージ保存します。`storage` イベントで他タブのメタデータ・設定変更を検知し、キャッシュタブを更新します。
- 起動時とキャッシュタブ表示時に Cache Storage の実キーとメタデータを照合し、メタデータにない孤児キーを削除し、実体のないメタデータページを除去して容量を再計算します。
- 上限超過時は最終使用日時が古い本×画質から LRU で削除します。上限は設定で変更でき、変更時に即時再評価します。未使用削除は設定日数より古い本を対象にします。
- ログアウトしてもローカルキャッシュを自動削除しません。全消去はキャッシュタブの手動操作で行います。蔵書削除時はその本の低画質・高画質キャッシュと通知も削除します。
- アプリは定期的・フォーカス時・オンライン復帰時に `/api/v1/version` を確認し、サーバーの `X-App-Version` と画面のバージョンが不一致なら更新バナーを表示します。ページ画像は長期キャッシュ（`immutable`）で古い `X-App-Version` ヘッダーを保持するため、画像取得の応答はバージョン判定に使いません。JSON API の GET は `cache: 'no-store'` で取得します。同じイベントで Service Worker 登録の `update()` も試し、登録は `updateViaCache: 'none'` で行います。更新バナーのリロードボタンは二重実行を防ぎ、Service Worker 登録を `update()` してから `unregister()` し、`nekono-shell-*` のキャッシュだけを削除してから、現在のハッシュを保った `/?_v=<timestamp>` へ `location.replace()` します。ページキャッシュは削除しません。旧クライアントの `location.reload()` でも、新 Service Worker の install が旧シェルキャッシュを先に削除することで新しいシェルを取得できます。注釈編集中のデータを失わせないよう、`controllerchange` による自動リロードは行わず、更新バナーとリロードボタンで明示的に更新します。
- オフラインでできるのは、キャッシュ済みページの閲覧、本文選択、目次、注釈の追加・削除です。ビューア内検索と全書籍検索はオフラインでは使えません。未キャッシュページの閲覧、検索、取り込み、書き出し、承認、書誌変更もできません。オンライン復帰時と画面復帰時に未同期の注釈操作を送信し、LWW で統合します。

## 11. PDF 書き出し

- 書き出しは非同期ジョブで、完了後に `exports/<job-id>.pdf` のダウンロード URL を返します。ジョブは保存済みページ画像をページ寸法の PDF ページとして並べ、DB の目次ツリーをしおりとして書き込みます。DB の目次が空ならしおりを除去します。ページ寸法・ページ順・目次・7日後の定期削除は注釈の有無で共通です。
- 画像背景は PDF から生成する経路を使わず、保存済みのページ画像（JPEG/PNG/WebP）から生成します。JPEG は元データをそのまま埋め込み、SOF の成分数から色空間を決めます（1成分 `/DeviceGray`、3成分 `/DeviceRGB`、4成分 `/DeviceCMYK`）。4成分で Adobe APP14 の transform=0（反転 CMYK）のときだけ `/Decode [1 0 1 0 1 0 1 0]` を付け、transform=2（YCCK）は二重反転を避けるため付けません。未知の transform と重複 SOF は拒否し、ヘッダ内の余剰 `0xFF 0x00` はスキップして再同期します。PNG と WebP は画素寸法を保って損失なしで RGB（透過があれば SMask）へデコードして埋め込みます。旧形式の PDF 背景ページを含む本は `legacy_pdf_background` エラーで失敗します。
- `POST /api/v1/books/{id}/exports` の `annotations` が `true` のとき、ワーカーはページごとに `elements` の現在状態を読み、背景の上へページ順・要素順にベクターで合成します。`false` または省略時は注釈なし PDF を書き出します。Web UI の書き出しは注釈を含める `annotations: true` を送ります。
  - ストローク: ペンは筆圧と傾きに応じた線幅（`width * (0.4 + 0.6 * pressure) * (1 + 0.25 * tilt)`）で二次ベジェを描き、点が1つの場合は円で描きます。マーカーは `color[3]` のα（既定 0.5）と乗算ブレンドで描きます。座標は PDF pt・原点左上・y 下向きを PDF のページ座標へ変換します。
  - テキスト: `frame` 内をクリップし、`align`（left/center/right）に従って折り返して描画します。`font` は `sans`=Noto Sans JP、`serif`=Noto Serif JP、`rounded`=M PLUS Rounded 1c に対応し、`font_size`・`color` を使います。フォントは TrueType を PDF に埋め込み、Identity-H と ToUnicode CMap でコピー・検索可能にします。改行と折り返し幅はビューアの Canvas と同じ規則（改行文字分割、文字単位の幅判定、行送り `1.25 * font_size`）です。
  - 画像: `attachment` の `assets/<sha256>` を読み、`frame` に合わせて埋め込みます。JPEG は背景と同じ経路で元データのまま成分数に応じた色空間へ埋め込み、PNG と WebP はデコードして RGB で埋め込みます。WebP の透過は SMask で保持します。
- フォントは Docker ビルド時に `server/internal/web/static/fonts` へ取得してバイナリへ埋め込みます。実行時は埋め込みファイル→`LIBRARY_FONT_DIR`→`/fonts` の順で探します。テキスト注釈があるのに必要なフォントが見つからない場合は、文字を黙って省略せず `font_missing` エラーで失敗します。ストローク・画像だけの書き出しはフォントが無くても成功します。
- テストではフォントを `server/scripts/fetch-fonts.sh` で取得して埋め込みます。フォントが無い環境では生成フォント依存のラスタライズテストをスキップしますが、`font_missing` の挙動はテストします。
- `.goodnotes` への書き戻しは行いません。書き出しファイルは7日後に定期ジョブで削除します。

## 12. 運用・バックアップ

- 配布は Docker Compose で行い、`tailscale` が TLS を終端して UDS の `app.sock` へ転送します。`redirect-https` が 80 番を HTTPS へリダイレクトします。
- 環境変数は `LIBRARY_USERNAME`、`LIBRARY_PASSWORD_HASH`、`LIBRARY_RP_ID`、`LIBRARY_ORIGIN`、`DATABASE_DSN`、`LISTEN_UDS`、`LIBRARY_CACHE`、`S3_*`、`LIBRARY_STORAGE_BACKEND`（開発用 local）などです。
- 永続化対象は PostgreSQL ボリューム、VersityGW のストレージボリューム、Tailscale の状態、`deploy/secret/` の秘密情報です。`app-cache` とソケット用ボリュームは再生成可能なのでバックアップしません。
- CLI は `library-server hash-password`、`library-server auth clear-passkeys`、`library-server`（HTTP サーバーとワーカー起動）を持ちます。
- コンテナイメージは distroless をベースにし、起動後にキャッシュとソケットディレクトリの所有権を整えて非 root UID へ降権します。Web フォントはビルド時に固定コミットから取得して SHA-256 を検証し、ライセンスファイルを同梱します。
- 配布イメージ（Tailscale・Caddy・PostgreSQL/PGroonga・VersityGW）と Docker ビルドのベースイメージはタグと digest を併記して固定します。`ghcr.io/nananek/nekono-library:latest` は自前ビルドイメージなので固定対象外です。
- バックアップは `pg_dump` とストレージボリュームの xattr 付きコピーで取ります。復元手順は README に記載し、復元後の ETag と Content-Type の確認は手動で行います（自動テストは未整備です）。

## 13. テスト・CI

- Go: `gofmt`、`go vet`、`go test ./...` を実行します。PDF のメタデータ尊重（回転・CropBox・UserUnit・埋め込み画像のネイティブ解像度保持・フォールバック描画）、文字コードと UTF-16 デコード、取り込み後の画像保存と元 PDF 非保存、旧 PDF 背景の 409 とアセット削除、書き出し、注釈、キャッシュ API をユニットテストで確認します。PDF 書き出しではグレースケール・RGB・CMYK・Adobe APP14 の transform=0（反転 CMYK）と transform=2（YCCK）JPEG の色空間・Decode 配列・ラスタライズ色、背景と注釈の各経路、元 DCT ストリーム保持、余剰 `0xFF 0x00` の再同期と重複 SOF 拒否を確認します。ページ画像のキャンセルと描画枠待ちの中断、キャンセルされた待機要求が描画もキャッシュ書き込みもしないことも確認します。
- 画像アセット API は認証、PNG/JPEG/WebP の成功、他形式・破損画像・サイズ上限の拒否、SHA-256 保存、配信ヘッダーをテストします。WebP は取り込みと PDF 書き出しの透過保持をテストします。Playwright E2E はファイル選択と貼り付けボタンによる画像追加、テキスト貼り付け、通常の paste イベント、再読み込み後の永続化、画像アセット取得と描画、移動・削除、PDF 書き出し、320px のツールバーを確認します。
- `.goodnotes` の固定 fixture（`server/internal/importer/testdata/goodnotes-textbox`・`goodnotes-highlights`・`goodnotes-test2` と対応する書き出し PDF）は、ページ数・寸法・背景（PDF 添付の画像化と JPEG 画像要素）・field 7 ストローク・field 8 RTF と field 21/32 テキスト・内側 frame の PDF 実測一致・f3 文字色・f5 マーカー分離と描画幅の近似を通常のユニットテストで検証します。
- 注釈付き PDF 書き出しは、合成 `.goodnotes` fixture の取り込み→書き出し→PDF パース／テキスト抽出／ラスタライズまでをテストし、2 ページのページ順・寸法、背景に重なる注釈の位置・色・半透明マーカー・テキスト・画像、書き出しテキスト層を確認します。上下対称のページに上端・下端の文字・ストローク・画像を置き、ページ背景も含めて上下が反転しないこと、合成座標の frame `[60,48,110,24]` の文字がページ上部側に出ることをピクセル位置で確認します。フォントが無い場合に `font_missing` になることと、ストロークのみの書き出しは成功することも確認します。
- 統合テストは環境変数 `LIBRARY_TEST_DATABASE_DSN` と S3 ソケット設定がある場合に実行し、PostgreSQL + PGroonga + VersityGW を UDS で使って取り込み・検索・書き出し・再起動を確認します。分割アップロードは、非重複オフセットと同一オフセットの並行 PUT、隙間のある complete の拒否、パート SHA-256 不一致と部分修復の拒否、削除・期限切れ回収と PUT/complete の競合、`completing` 状態からの再実行、回収キューの削除再試行を統合テストで固定します。あわせて、期限切れ・取り込み途中で残った `completed` / `importing` アップロードとオブジェクトの回収、取り込み中の行を消さないこと、`.goodnotes` など PDF 以外の取り込みでアップロード全量をメモリへ読まないこと、複数 worker の起動時に処理中の `running` ジョブを再キューしないことも統合テストで固定します。
- Playwright E2E は Chromium で認証、設定タブ、ライセンス、アップロード、ビューア、注釈、書き出し、キャッシュ（LRU・2タブ整合性・通知進捗・Blob URL 解放）、更新バナー、モバイルレイアウトを確認します。ビューアのページ連打は5回・10回・20回で最終ページの高画質だけを要求し、途中ページの `w=1600` を発行せず、低画質をキャッシュから即時表示することを確認します。取得中の高画質は遷移で中断され、低速回線でもフルスピードでも最終ページが表示されます。CDP で下り 500KB/s・遅延 30ms に制限した場合、`w=1600` の要求が最終ページ分だけであることを確認します。20ページ本では、バックグラウンドの低画質キャッシュが動いている状態で次ボタンを 60ms 間隔で20回押し、低速回線では最終ページの `w=450` と `w=1600` の完了、スピナーが残らないこと、スキップされた低画質要求の中断または同時進行の抑制を確認します。帯域制限なしのフルスピードでは、最終ページ表示までの時間、`w=450` と `w=1600` の同時進行数、`Server-Timing` の `queue` と `render` 時間が上限内に収まることを確認します。スタイラス優先は、ペン入力後の指描画・消去の抑止、手のひらツールとスワイプの維持、マウス描画、設定 OFF での指描画、パレットの間隔と画面内への収まりを確認します。ペン入力直後300ms以内の手のひら切替、ペンダウン中のままのツール切替、window の `pointerup` による解除後の指パンも確認します。パームタッチの stage での `pointerdown`、window での `pointerup`、`pointerup` を取りこぼした場合の blur とツール切替、1本指タッチでのパンとスワイプ、2本指ピンチも確認します。Service Worker を有効にした E2E では、古い `nekono-shell-*` キャッシュと更新バナーがある状態でリロードボタンを押すと旧シェルキャッシュが消えて新しいシェルと登録に切り替わること、`nekono-lowres-pages-v1` が残ること、オンライン時は制御中でも `/app.js` をネットワークから取得し、オフライン時はシェルキャッシュへフォールバックすることを確認します。旧 Service Worker と旧シェルのクライアントが本を読んでいる間に新バージョンへ切り替わり、ページめくりで更新バナーが表示されたあと、リロードで新しいシェルへ移り、キャッシュ済み画像の古い `X-App-Version` ヘッダーでバナーが再表示されないことを確認します。新しいシェルでのリロードでは `_v` クエリとリーダーのハッシュが維持されることも確認します。疎通ベンチマークは API RTT 10回、1MiB ペイロード3回の計測と中央値・最小・最大の表示、参考のページ画像取得を確認します。
- モバイルは 320px・360px・390px と Pixel 10a 相当（412×915 CSS px、DPR 2.625、`isMobile`/`hasTouch`、Android 16 Chrome の UA、縦横）で、一覧・各設定タブ・ビューア・通知パネル・モーダル・コンテクストメニューの横はみ出しと操作可能領域を検査します。タッチのパン・ピンチ・スワイプと長押しコンテクストメニューも確認します。
- GitHub Actions の各アクションはコミット SHA で固定し、コメントに元のバージョンタグを残します。CI・E2E・Dockerfile が参照する外部イメージも digest で固定します。
- GitHub Actions は Go テスト、PGroonga + VersityGW 統合テスト、Playwright E2E、サーバーイメージのビルドを実行します。Playwright E2E は `--shard=X/3`（`1/3`〜`3/3`）の 3 シャードを matrix で並列実行し、各シャードが独立した PostgreSQL/PGroonga・VersityGW・アプリを起動します。サーバーイメージは GHCR の `buildcache` タグにレイヤーキャッシュを保存し、同一リポジトリの Pull Request と `main` のビルド間で共有します。フォークからの Pull Request はキャッシュを使いません。E2E は `~/.cache/ms-playwright` を `e2e/package-lock.json` のハッシュでキャッシュします。

## 14. マイルストーン

1. **M1（実装済み）**: Go サーバー骨格、PostgreSQL スキーマ、オブジェクトストレージ、UDS 配線と Tailscale/Caddy、パスワード＋パスキー認証、分割アップロード、PDF・`.goodnotes`・スキャン本 ZIP の画像ベース取り込み、PGroonga 検索、PWA 閲覧。
2. **M2（一部実装済み）**: 注釈モデルと操作ログ同期、ペン・マーカー・テキスト・消しゴム、目次、OCR テキスト層の修正 API、注釈付き PDF 書き出し。目次編集 API は将来対応。
3. **M3（一部実装済み・将来）**: MCP の読み取りツール、承認付き蔵書管理ツール、Web UI の承認画面、エージェント用トークン管理。承認画面と一部 API は今後拡充。
4. **M4（将来）**: Flutter（Android / Linux）。ページ画像のローカルキャッシュ、オフライン保存、操作キュー同期。
5. **M5（一部実装済み）**: PWA のページキャッシュ（低画質・高画質、容量上限、未使用削除、タブ間整合）、通知センター、ベンチマーク、更新検知、バックアップ・復元手順（手動確認、自動テストは未整備）。全冊オフライン保存と承認画面は将来対応。
