# nekono-library

PDF・GoodNotes 6（`.goodnotes`）・スキャン本 ZIP を同じ蔵書として管理する電子書籍ライブラリです。設計書は [docs/design.md](docs/design.md) にあります。

現在は M1（サーバー骨格、認証、アップロードと取り込み、検索、ビューア PWA、書き出し PDF）に加え、M2 として注釈モデルと操作ログ同期 API、PWA ビューアの注釈編集 UI、注釈付き PDF 書き出しを実装しています。PDF と `.goodnotes` の背景はページ画像として保存し、取り込んだ PDF 自体は保存しません。低画質・高画質のページキャッシュ、通知センター、疎通ベンチマーク、更新検知も PWA に含みます。

## 構成

```
server/                    Go 単一バイナリ
  cmd/library-server/      サーバーと CLI
  internal/config/         環境変数 (LIBRARY_* など)
  internal/db/             pgx/v5 と埋め込み SQL マイグレーション
  internal/storage/        BlobStore（ローカル / VersityGW S3 UDS）
  internal/auth/           Argon2id・セッション・WebAuthn パスキー
  internal/annotations/    注釈要素モデルの検証と正規化
  internal/api/            /api/v1 と go:embed した PWA
  internal/jobs/           取り込み・書き出し・期限切れ掃除のワーカー
  internal/importer/       中身判定、PDF / .goodnotes / スキャン本 ZIP 解析
  internal/search/         正規化と PGroonga 検索
  internal/web/static/     ビルド不要の ES モジュール PWA
deploy/                    docker compose、serve.json、config/（*.env.example と Caddyfile）、secret/*.env（Git 対象外）
```

## セットアップ（Docker Compose）

Docker Compose v2.30 以降を使ってください。`env_file` の `format: raw` を使用します。

1. 非秘密の設定は `deploy/config/*.env.example` から `deploy/config/*.env` を作り、秘密情報は `deploy/secret/` にファイルを分けて 0600 で置きます。`deploy/volumes/`、`deploy/secret/`、`deploy/config/*.env` は Git の対象外です。

   ```sh
   cp deploy/config/app.env.example deploy/config/app.env
   cp deploy/config/db.env.example deploy/config/db.env
   cp deploy/config/storage.env.example deploy/config/storage.env
   cp deploy/config/tailscale.env.example deploy/config/tailscale.env
   mkdir -p deploy/secret
   cat > deploy/secret/app.env <<'EOF'
   LIBRARY_PASSWORD_HASH=replace
   S3_ACCESS_KEY=library
   S3_SECRET_KEY=replace-with-a-long-random-secret
   EOF
   cat > deploy/secret/storage.env <<'EOF'
   ROOT_ACCESS_KEY=library
   ROOT_SECRET_KEY=replace-with-a-long-random-secret
   EOF
   cat > deploy/secret/tailscale.env <<'EOF'
   TS_AUTHKEY=
   EOF
   chmod 600 deploy/secret/*.env
   ```

   - `deploy/config/app.env`: WebAuthn の RP ID / Origin、ログインユーザー名、DB DSN、UDS とキャッシュのパス、S3 の接続先。
   - `deploy/secret/app.env`: `LIBRARY_PASSWORD_HASH`、`S3_ACCESS_KEY`、`S3_SECRET_KEY`。
   - `deploy/config/db.env`: PostgreSQL の DB 名・ユーザー名・認証方式。
   - `deploy/config/storage.env`: `VGW_*` の非秘密設定。`deploy/secret/storage.env` の `ROOT_ACCESS_KEY` / `ROOT_SECRET_KEY` は `app.env` の S3 キーと同じ値にします。
   - `deploy/config/tailscale.env`: Tailscale の状態ディレクトリと serve 設定。`deploy/secret/tailscale.env` の `TS_AUTHKEY` は既存状態を再利用する間は空でも構いません。

   永続データは `deploy/volumes/postgres`、`deploy/volumes/versitygw`、`deploy/volumes/tailscale` のバインドマウントに置かれます。Compose の `${...}` 補間は秘密情報には使いません。
2. パスワードハッシュを生成します（平文は保存もログ出力もしません）。

   ```sh
   printf '%s\n' 'your-password' | docker compose -f deploy/docker-compose.yml run --rm -T app hash-password
   ```

   出力された `$argon2id$...` を `deploy/secret/app.env` の `LIBRARY_PASSWORD_HASH` に設定します。各 `env_file` は `format: raw` で読み込むため、`$` はそのまま書きます。
3. `docker compose -f deploy/docker-compose.yml up -d`

   コンテナイメージは既定で `ghcr.io/nananek/nekono-library:latest` を使います。ローカルの `server` をビルドして同じ compose で動かす場合は、先に `docker build -t ghcr.io/nananek/nekono-library:latest server` でイメージを差し替えてください。

   `tailscale`・`redirect-https`・`db`・`storage` の外部イメージは `image:tag@sha256:...` で digest を固定しています。`ghcr.io/nananek/nekono-library:latest` はこのリポジトリ自身がビルドするイメージなので digest 固定の対象外です。

`app`・`db`・`storage` は `network_mode: "none"` で、共有ボリューム上の UDS だけで通信します。外部ネットワークを持つのは `tailscale` と、そのネットワーク名前空間を共有して 80→443 リダイレクトを担う `redirect-https` だけです。`app` は UDS 共有のため `group_add: ["0"]` で補助グループ 0 を保持し、降権後もそのグループを残します。

パスキーを失ったときはホストの CLI でパスキーとセッションを消し、パスワードログインに戻せます。

```sh
docker compose -f deploy/docker-compose.yml exec app /usr/local/bin/library-server auth clear-passkeys
```

パスワードログインはクライアント送信元 IP とユーザー名の組ごとに 15 分間で 10 回まで、パスキー検証は `challenge_id` ごとに 15 分間で 10 回まで、さらに検証失敗は送信元 IP ごとに 15 分間で 10 回までに制限されます。パスキー検証は有効なチャレンジを消費した後にだけ数え、未認証の `login/verify` を不正な `challenge_id` で送ってもパスキーやパスワードのカウンタを消費しません。`login/options` は送信元 IP ごとに 15 分間で 60 回までです。パスワード用とパスキー用は別のレート制限インスタンスで、未認証のパスキー試行でパスワードのカウンタを追い出せません。パスキー登録済みの間はパスワード試行でレート制限を消費せずパスキー必須を返します。ユーザー名は最大 256 バイトで、オーナー名以外はレート制限のキーを作りません。

送信元 IP は TCP では `RemoteAddr` のホスト部（ポートを含めない）を使います。本番の `app` は UDS のみを待ち受けて tailscale serve サイドカーから転送されるため、Unix ソケット接続（`RemoteAddr` が `@` など）からのみ `X-Forwarded-For` の末尾（信頼できるプロキシが付与したクライアント IP）または `X-Real-IP` を採用し、TCP 接続の転送ヘッダは無視します。レート制限のキーは SHA-256 固定長ダイジェストで保持し、各インスタンスのキー数は最大 4096 件です。掃除はバックグラウンドタイマーではなく `Allow` 呼び出し時にウィンドウ経過分を削除し、上限到達時は期限切れを掃除してからウィンドウ内で上限に達していないキーの中の最古を追い出します。全キーが上限に達していて追い出せない場合は、キー単位の有界なオーバーフロー枠（通常エントリと同じ上限・ウィンドウ、キー数は通常エントリと同数まで）で新規キーを計数し、上限超過やオーバーフロー枠の満杯時は拒否します。オーバーフロー中の試行も Reset で消え、通常エントリへ空きができた場合は同じキーのオーバーフロー試行を引き継ぎます。期限切れのチャレンジとセッションは、ジョブワーカーの起動時と 10 分ごとのクリーンアップで削除されます。

## 環境変数

| 変数 | 内容 |
|---|---|
| `LIBRARY_USERNAME` / `LIBRARY_PASSWORD_HASH` | 必須。Argon2id PHC 形式のみ受け付けます |
| `LIBRARY_RP_ID` / `LIBRARY_ORIGIN` | WebAuthn の RP ID と HTTPS Origin |
| `DATABASE_DSN` | PostgreSQL の UDS DSN |
| `LISTEN_UDS` | HTTP 待ち受け UDS |
| `LIBRARY_CACHE` | 再生成可能なページキャッシュ |
| `S3_SOCKET` / `S3_ENDPOINT` / `S3_REGION` / `S3_BUCKET` / `S3_ACCESS_KEY` / `S3_SECRET_KEY` | VersityGW 接続 |
| `LIBRARY_STORAGE_BACKEND=local` / `LIBRARY_STORAGE_DIR` | 開発用ローカルディレクトリ実装 |

`LIBRARY_USERNAME` か `LIBRARY_PASSWORD_HASH` が未設定・不正な形式のときは起動しません。本番 compose では、非秘密の設定を `deploy/config/<対象>.env`、秘密情報を `deploy/secret/<対象>.env` に分けて置きます。

## バックアップ

永続化対象は次の4つです。

- `deploy/volumes/postgres`: PostgreSQL のデータ。`docker compose -f deploy/docker-compose.yml exec -T db sh -c 'pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB"' > backup.sql` などで論理バックアップを取るか、停止後にディレクトリをコピーします。
- `deploy/volumes/versitygw`: VersityGW のオブジェクト。`rsync -aX` や `tar --xattrs` など、ユーザー xattr を保持する方法でコピーします。xattr を失うと ETag や Content-Type が失われます。
- `deploy/volumes/tailscale`: Tailscale のノード状態。
- `deploy/secret/`: `*.env` の秘密情報（0600）。DB・ストレージとは別に安全な場所へ保管します。

`app-cache` は再生成できるため対象外です。`run-edge`、`pg-socket`、`storage-socket` も一時ソケット用で対象外です。

### 復元

復元はバックアップ対象ごとに次の手順で行います。ボリュームの所有者や xattr を保つため、必要に応じて `rsync` は root 権限で実行します。各コマンドは終了コードが 0 であることを確認してから次へ進みます。

**PostgreSQL**

`pg_dump` の SQL から戻す場合は、`app` を停止し `db` を起動したまま、空のデータベースを作り直して `psql` に流し込みます。`psql` には `-v ON_ERROR_STOP=1` と `--single-transaction` を付け、途中の SQL エラーで失敗することを終了コードで確認します。

```sh
docker compose -f deploy/docker-compose.yml stop app
docker compose -f deploy/docker-compose.yml exec db sh -c 'dropdb -U "$POSTGRES_USER" "$POSTGRES_DB" && createdb -U "$POSTGRES_USER" "$POSTGRES_DB"'
docker compose -f deploy/docker-compose.yml exec -T db sh -c 'psql -v ON_ERROR_STOP=1 --single-transaction -U "$POSTGRES_USER" -d "$POSTGRES_DB"' < backup.sql
```

ディレクトリごと差し替える場合は `app` と `db` を停止し、`deploy/volumes/postgres` の所有者・権限を保って入れ替えてから `db` を起動します。

```sh
docker compose -f deploy/docker-compose.yml stop app db
rsync -aAX --delete /path/to/postgres-backup/ deploy/volumes/postgres/
docker compose -f deploy/docker-compose.yml up -d db
```

**VersityGW**

`app` と `storage` を停止し、`deploy/volumes/versitygw` へユーザー xattr を保ったまま戻します。バックアップ後に増えたファイルを残さないよう `--delete` を付けます。

```sh
docker compose -f deploy/docker-compose.yml stop app storage
rsync -aX --delete /path/to/versitygw-backup/ deploy/volumes/versitygw/
```

**Tailscale と秘密情報**

`deploy/secret/*.env` は 0600 で戻します。

```sh
install -d -m 700 deploy/secret
install -m 600 /path/to/secret/*.env deploy/secret/
```

Tailscale の状態を戻す場合は `tailscale` と `redirect-https` を停止してから `deploy/volumes/tailscale` を差し替えます。状態を戻さず、`deploy/secret/tailscale.env` に `TS_AUTHKEY` を設定して再参加してもかまいません。

```sh
docker compose -f deploy/docker-compose.yml stop tailscale redirect-https
rsync -a --delete /path/to/tailscale-backup/ deploy/volumes/tailscale/
```

`db`・`storage`・`tailscale` などの復元が終わったら `docker compose -f deploy/docker-compose.yml up -d` で起動します。

ボリュームのスナップショットから戻す場合は、`app`・`db`・`storage`・`tailscale`・`redirect-https` を停止し、各ボリュームをスナップショット時点の内容へ戻してから起動します（ファイルシステムごと戻るため xattr も保持されます）。

**確認**

起動後、復元したストレージのオブジェクトで ETag と Content-Type がバックアップ前と同じ値であることを確認します。たとえばファイルの xattr は次のように確認できます。

```sh
getfattr -d -m '^user\.(etag|content-type)$' deploy/volumes/versitygw/library/assets/<sha256>
```

復元の自動テストは未整備です。

## CLI

```sh
library-server hash-password            # 標準入力から読み、Argon2id ハッシュを標準出力へ
library-server auth clear-passkeys      # 全パスキー・セッション・チャレンジを削除
library-server                          # HTTP サーバーとジョブワーカーを起動
```

## Docker イメージ

実行イメージは `gcr.io/distroless/cc-debian12` ベースで、shell や `docker-entrypoint.sh` を含みません。`ENTRYPOINT` は `/usr/local/bin/library-server` を直接起動し、root で起動後に `/run/library` と `/var/cache/library` の所有権を整えて uid/gid `10001:10001` へ降権します。`/usr/local/bin/library-server` 以外の CLI も同じエントリポイント経由で実行できます。

GitHub Actions で `main` への push と `v*` タグの push 時に `ghcr.io/nananek/nekono-library` へイメージを push します。Pull Request ではビルドのみ行います。Docker ビルドは `ghcr.io/nananek/nekono-library:buildcache` にレイヤーキャッシュを保存し、同一リポジトリの Pull Request が更新したキャッシュを `main` のビルドで読みます。フォークからの Pull Request はキャッシュへの読み書きを行いません。

GitHub Actions の各アクションはコミット SHA で固定し、コメントに元のバージョンタグを残します。`server/Dockerfile`・CI・`deploy/docker-compose.yml`・E2E が参照する外部イメージも digest 付きで固定します。自前ビルドイメージの `ghcr.io/nananek/nekono-library:latest` は digest 固定の対象外です。

```sh
docker pull ghcr.io/nananek/nekono-library:latest
```

初回 push 後、パッケージは既定で非公開です。公開するにはリポジトリまたはアカウント/Organization の Packages ページで `nekono-library` を開き、Package settings → Danger Zone → Change visibility から `Public` に変更します。

Web フォントの Noto Sans JP・Noto Serif JP・M PLUS Rounded 1c は git にバイナリを置かず、`server/Dockerfile` のビルド時に取得してイメージへ同梱します。Noto と M PLUS Rounded 1c のフォント本体は Google Fonts リポジトリの固定コミット `d50d12f162efc7bde4ce60f64b03949c56c9f317` から取得し、M PLUS Rounded 1c の OFL ライセンスは上流の `coz-m/MPLUS_FONTS` 固定コミット `eb604901d6f04b6f7f2a84b0378c58df84a9dba6` から取得します。イメージ内では `/fonts/NotoSansJP.ttf`、`/fonts/NotoSerifJP.ttf`、`/fonts/MPLUSRounded1c-Regular.ttf`、`/fonts/MPLUSRounded1c-Bold.ttf`、`/fonts/OFL-NotoSansJP.txt`、`/fonts/OFL-NotoSerifJP.txt`、`/fonts/OFL-MPLUSRounded1c.txt` として配信されます。取得したフォントとライセンスは SHA-256 を検証し、不一致や欠損時は取得処理を失敗させます。ライセンス全文（各フォントの OFL 1.1 とアプリ本体の AGPL-3.0）は `server/internal/web/static/licenses/` に静的ファイルとして同梱し、設定画面の「ライセンス表記」で確認できます。詳細は `server/internal/web/static/fonts/README.md` を参照してください。

## 注釈同期 API（M2 第1スライス）

注釈は PDF pt の座標（原点左上、y 下向き）で表し、色は RGBA の `[0,1]` です。ストロークの点は `[x, y, pressure?, tiltX?, tiltY?]` の3〜5要素で、筆圧を省略すると `1`、傾きを省略すると `0` として正規化します。`tiltX` / `tiltY` は Pointer Events と同じく -90〜90 の範囲です。3要素の入力は3要素、4要素の入力は4要素（`tiltX` のみ）、5要素の入力は5要素として正規化して保持します。保存する要素は `stroke` / `text` / `image` の3種類で、`id` は操作の `elem_id` と一致する UUID でなければなりません。テキストの `font` は `sans`（Noto Sans JP）、`serif`（Noto Serif JP）、`rounded`（M PLUS Rounded 1c）のいずれかで、省略時・空文字は `sans` として正規化します。

```json
{"id":"uuid","type":"stroke","tool":"pen","color":[0.1,0.1,0.1,1.0],"width":2.0,"points":[[x,y,0.8]]}
{"id":"uuid","type":"text","frame":[x,y,w,h],"text":"本文","font":"sans","font_size":10.0,"color":[0,0,0,1],"align":"left"}
{"id":"uuid","type":"image","attachment":"<sha256 hex>","frame":[x,y,w,h]}
```

| メソッド・パス | 用途 |
|---|---|
| `POST /api/v1/devices` | 端末を登録・更新する。`{id?, name}` を受け取り、`id` 省略時は UUID を発行する |
| `GET /api/v1/devices` | 登録済み端末の一覧 |
| `POST /api/v1/books/{id}/ops` | 操作を1件または配列で追記する（認証必須、1リクエスト最大1000件・16MiB） |
| `GET /api/v1/books/{id}/changes?since=<cursor>&limit=` | カーソルより後の操作ログを返す。`limit` は既定200・最大1000 |
| `GET /api/v1/books/{id}/pages/{n}` | `{n}` は1始まりのページ番号。ページ情報と、`elements` テーブルの現在状態から作った注釈スナップショット。クライアント同期用に `element_lww`（削除済み要素を含む要素ごとの現在の LWW メタデータ）と `annotation_cursor`（スナップショット取得前の最新操作カーソル）も返す |
| `POST /api/v1/books/{id}/assets` | 画像注釈用の PNG/JPEG/WebP を最大 20MiB で受け付け、デコード検証して `assets/<sha256>` に保存する。`{attachment, width_px, height_px, content_type}` を返す |
| `GET /api/v1/books/{id}/assets/{sha256}` | 保存済み画像アセットを認証付きで配信する。`Content-Type` と `Cache-Control: private, max-age=31536000, immutable` を返す |

端末 ID は 1〜64 文字の `[A-Za-z0-9][A-Za-z0-9._:-]*` です。操作の `device_id` は事前に登録済みでなければ拒否します。操作は `{op_id, page_idx, elem_id, kind, element?, lww: {counter, hash}, device_id}`（`page_idx` は1始まりのページ番号）で、`kind` は `upsert` または `delete` です。`delete` では `element` を省略するか `null` にします。1件のリクエストに不正な操作や要素が含まれる場合は、バッチ全体を拒否して何も追記しません。

`op_id` は冪等キーです。同じ内容の再送は新しい操作を追記せず `duplicate` と元の `cursor` を返し、同じ `op_id` に違う内容を送ると `409 op_conflict` になります。新規操作は必ず `ops` に追記し、要素単位の LWW を `(counter, hash, device_id)` の順で比較します。勝った場合は `elements` を更新して `status: "applied"`、負けた場合は `elements` を変えずに `status: "stale"` と現在の勝者 `winner` を返します。同一 `(counter, hash, device_id)` は勝敗なしとして `stale` です。要素の書き込みは書籍単位の行ロックとトランザクションで直列化します。

```json
{
  "results": [
    {"op_id":"uuid","cursor":12,"status":"applied"},
    {"op_id":"uuid","cursor":13,"status":"stale","winner":{"counter":11,"hash":"h","device_id":"dev-b","deleted":false}},
    {"op_id":"uuid","cursor":12,"status":"duplicate"}
  ]
}
```

`GET /changes` は `{"book_id","ops","next_cursor","has_more"}` を返します。各操作には `cursor`, `op_id`, `page_idx`（1始まりのページ番号）, `elem_id`, `kind`, `lww`, `device_id`, `ts` が入り、`upsert` では正規化済みの `element` も入ります。古い操作も操作ログとして返すため、クライアントは受け取った順に LWW を適用します。ページの `elements` スナップショットは現在状態、`element_lww` は削除済み要素を含む現在の LWW、`annotation_cursor` はそのスナップショットに対応するカーソルです。削除済みの要素はスナップショットに含まれず、古い upsert が後から来ても LWW で復活しません。

## テスト

Go のツールチェーンは 1.26 が必要です。CGO を使うため gcc のある環境で実行します。GitHub Actions（`.github/workflows/ci.yml`）では、unit テスト（gofmt / go vet / go test）、PGroonga + VersityGW を UDS で立てた統合テスト、Playwright によるブラウザ E2E（`--shard=X/3` の 3 シャードに分割して並列実行）、`server/Dockerfile` のビルドを実行します。E2E の Playwright ブラウザは `e2e/package-lock.json` のハッシュをキーにキャッシュします。

```sh
cd server
bash scripts/fetch-fonts.sh
CGO_ENABLED=1 go test ./...
```

テスト用フォントは Docker ビルドと同じ固定コミットから `server/scripts` の取得スクリプトで `internal/web/static/fonts` に保存し、取得後に SHA-256 を検証します。取得したファイルは Git の対象外です。フォントが無い環境では、ストローク・画像だけの注釈付き書き出しは動作し、テキスト注釈の描画検証テストはスキップされ、実行時にテキスト注釈を書き出そうとすると `font_missing` エラーになります。

リポジトリには動作確認用の小さな固定 fixture（`server/internal/importer/testdata/` の `goodnotes-textbox`・`goodnotes-highlights`・`goodnotes-test2` の `.goodnotes` と書き出し PDF のペア）を同梱し、通常のテストで検証します。

外部サービスを使う統合テストは環境変数で有効になります。

```sh
# PostgreSQL + PGroonga (UDS)。Migrate は advisory lock で直列化されるため並列実行のままで通る。
LIBRARY_TEST_DATABASE_DSN='host=/path/to/socket user=library dbname=library sslmode=disable' \
  go test ./internal/auth ./internal/db ./internal/jobs ./cmd/library-server
# VersityGW (S3 over UDS)。API の再起動相当（キャッシュ消失後の continue/complete）も確認する。
LIBRARY_TEST_DATABASE_DSN='host=/path/to/socket user=library dbname=library sslmode=disable' \
LIBRARY_TEST_S3_SOCKET=/path/to/s3.sock LIBRARY_TEST_S3_ACCESS_KEY=... LIBRARY_TEST_S3_SECRET_KEY=... \
  go test ./internal/storage ./internal/api
```

ブラウザ E2E は `e2e/` にあり、Node.js 22 と Playwright（Chromium）を使います。アプリ本体・PostgreSQL/PGroonga・VersityGW を実際に起動し、WebAuthn は CDP の virtual authenticator で検証します。

```sh
cd e2e
npm ci
npx playwright install --with-deps chromium
cd ..
bash e2e/scripts/run-e2e.sh npm --prefix e2e test
```

CI では Playwright E2E を `npx playwright test --shard=1/3`〜`3/3` の 3 シャードに分けて並列実行します。各シャードは独立した GitHub ランナー上で PostgreSQL/PGroonga・VersityGW・アプリを起動します。

`e2e/fixtures/` の小さな PDF とスキャン本 ZIP は `python3 e2e/fixtures/generate_fixtures.py` で再生成できます。

## M1 の範囲と既知の差分

- **PDF エンジン**: `pdfcpu`（構造・目次・ページ抽出/結合・画像からの PDF 生成）、`ledongthuc/pdf`（座標付きテキスト）、`go-fitz`（MuPDF によるページ描画）を使用しています。UniPDF は有効なライセンスキーがないと実行時に拒否されるため使っていません。
- **MuPDF の CJK フォント制約**: `go-fitz` 同梱の MuPDF は `TOFU` / `TOFU_CJK` 有効でビルドされており CJK ビルトインフォントを含みません。フォント埋め込み済み PDF は描画できますが、非埋め込みの CJK フォントを使う PDF のページ画像描画ではグリフが欠け、`syntax error: cannot find builtin CJK font` が stderr に出ます（go-fitz は warning callback のみ抑制し、error callback は抑制しません）。コンテナに CJK フォントを置くだけでは MuPDF が OS フォントを検索しないため解決せず、`fz_install_load_system_font_funcs` 等の登録または CJK フォント有効な MuPDF の再ビルドが必要です。テキスト抽出側はこの制約の影響を受けません。
- **`.goodnotes`**: 形式仕様は [docs/import-formats.md](docs/import-formats.md) にまとめています。背景 PDF はページごとに画像化して `assets/<sha256>` へ保存し、PDF チャンク自体は保存しません。添付画像は JPEG/PNG/WebP を元の画素寸法と形式のまま保存します。`notes/` のストローク（field 7、`bv41` の座標範囲・連続性を検証した生 float32 点列とパックの始点-終点直線近似。点が取れない退化ブロブは除外）、画像（field 1）、テキストボックス（field 8 の RTF と field 21 のラッパー内 field 32 の `bv41`/LZ4 テキスト）は `elements` テーブルへ保存し、ページ API の `elements` に返します。field 32 のラン style は field 3 を文字色（未指定は黒）、field 5 をマーカー色として扱い、field 5 があるテキストは marker stroke をテキストの直前に分離生成します（範囲は text の内側 frame 左上を起点に、text の単一 font_size を基準にした文字幅概算を改行・自動折り返しの行ごとに累積し、内側 frame 右端でクリップ。帯の太さは単一行で内側 frame 高さ、複数行で行送り基準の近似）。配置は left 固定です。field 32 の LZ4 展開は試行前に宣言サイズを課金し、1 要素 1 MiB・アーカイブ全体 8 MiB・要素数 4096（テキストと生成 marker の合計）を上限とし、不正ヘッダは割り当て前に拒否、超過時はスキップして警告を残します。要素の描画順は DB の `render_order` に保存し、取り込み配列順を維持しつつ注釈追加の新規要素を最前面に置きます。共有される添付ファイルは展開バジェットを共有し、1 回だけ読み込みます。検証は形式仕様に沿った合成 fixture に加え、同梱した小さな固定 fixture（`testdata/goodnotes-*.goodnotes` と書き出し PDF）の通常テストで行っています。
- **画像ベース取り込みと旧形式**: PDF はページの MediaBox/CropBox/UserUnit/Rotate と埋め込み画像を読み、画像主体のページは元画像の画素寸法と形式を尊重し、ベクター・複合ページはメタデータから画素寸法を計算して 300dpi 相当をフォールバックにします（極端な大寸法のみ上限を適用）。PDF 由来の元 PDF アセットは保存しません。旧形式の `pages.bg_ref.kind == "pdf"` の本は非対応で、ページ取得 API とページ画像 API が `409 legacy_pdf_background` を返します。一覧とビューアに「旧形式の本です。削除して取り込み直してください」と表示し、削除時に参照のない元 PDF アセットも削除します。
- **書き出し**: `POST /api/v1/books/{id}/exports` の `annotations` に `true` を渡すと、保存済みのページ画像を背景に、DB の `elements`（ストローク、テキスト、画像）をページ順にベクターで重ねて PDF を作ります。`false` または省略時は従来どおり背景画像だけを書き出します。ページ寸法・ページ順・DB の目次ツリー由来のしおり（空なら除去）・7日後の定期削除は共通です。テキストは Noto Sans JP / Noto Serif JP / M PLUS Rounded 1c を PDF に埋め込み、ToUnicode CMap を付けてコピー・検索できるようにします。フォントは Docker ビルド時に `server/internal/web/static/fonts` へ取得してバイナリへ埋め込み、実行時は埋め込み→`/fonts`（または `LIBRARY_FONT_DIR`）の順で探します。テキスト注釈があるのに必要なフォントが見つからない場合は、文字を省略せず `font_missing` で失敗します。画像背景と注釈画像は JPEG を元データのまま成分数に応じた色空間（1成分は `/DeviceGray`、3成分は `/DeviceRGB`、4成分は `/DeviceCMYK`。Adobe APP14 は transform=0 の反転 CMYK だけ `/Decode [1 0 1 0 1 0 1 0]` を付け、transform=2 の YCCK には付けない）で埋め込み、PNG と WebP は損失なしで RGB（透過があれば SMask）へデコードして元の画素寸法のまま埋め込みます。旧形式の PDF 背景を含む本は失敗します。`.goodnotes` への書き戻しは行いません。
- **アップロード**: Web/PWA の失敗後の再試行は未完了のセッションを破棄し、新しいセッションで先頭から送り直します。チャンクは `uploads/<id>.v-<version>` に書き、サイズ・オフセット・SHA-256・参照キーを DB トランザクションで記録してから参照を切り替えます（`app-cache` には依存しません）。upload ID は UUID として正規化し、同一 upload の PUT・完成・削除・期限切れ回収はロックで直列化します。`complete` は upload 行をロックしたトランザクション内でパート区間が宣言サイズまで隙間なく連続していることと各パート・チャンクの SHA-256 を検証し、不一致や穴があれば `409 incomplete_upload` で拒否します。検証済みの全体 digest を receipt として記録し、完成オブジェクトは `uploads/<id>.v-final` へ書いてから `uploads/<id>` へ反映するため、最終書き込み後の失敗でも冪等に再実行できます。`completing`・`finalizing` を永続化してから完成処理を再実行し、旧マルチパート形式はベースオブジェクトへ変換して互換性を保ちます。migration 005 より前の staged upload は再送を要求して `409` で拒否します。完成時は upload を `completed` として `completed_at` を記録し、取り込みワーカーはロック下で `importing` へ遷移して `importing_at` を更新します。取り込みに入らなかった `completed` や途中で落ちた `importing` は、`completed_at`（importing は `importing_at`）から24時間経過後に worker が行とオブジェクトを回収し、取り込み中の新しい `importing` 行は残します。PDF 以外の `.goodnotes`・スキャン本 ZIP は全量をメモリへ読まず一時ファイル経由で処理します。不要になった一時オブジェクトと旧マルチパートの abort は耐久キューへ状態遷移と同じトランザクションで記録し、削除失敗やクラッシュ後も worker が再試行します。ジョブの `running` 復旧はプロセス起動時に1回だけ実行し、複数 worker の起動で処理中のジョブを再キューしません。worker は処理中のジョブの advisory lock を保持し、`RecoverJobs` はロックが取得できた（処理者が落ちた）ジョブだけを復旧するため、別プロセスの生きた worker のジョブは奪いません。
- **スキャン本**: 宣言寸法と実画像寸法の不一致は警告（ジョブ結果の `warnings` とログ）に留めます。ZIP の実展開合計サイズも読みながら再検証します。ページ画像 API は保存済みページ画像から `w` に応じた JPEG を生成し `app-cache` にキャッシュします。旧形式の本は `409 legacy_pdf_background` を返します。
- **PWA**: 蔵書一覧の検索は `/api/v1/search`（PGroonga）を使い、スニペットと `viewer_url` を表示します。ビューアではトップバーの検索アイコンから開いている本だけを検索し、件数表示と前後移動、`word_boxes` に基づくページ上のハイライトを行うことができます。ビューア内検索はオンライン時のみ利用でき、検索結果は端末キャッシュやサービスワーカーへ保存しません。ページ画像の低画質（w=450）・高画質（w=1600）キャッシュ、LRU と未使用削除、キャッシュタブ、通知センター、疎通ベンチマーク、更新バナーを実装しています。全冊オフライン保存は将来対応です。

## M2 の範囲と既知の差分

- **第1スライス（実装済み）**: 注釈要素の検証、`devices` 登録、`ops` への冪等追記と要素単位 LWW、`changes` のカーソル差分、ページ注釈スナップショット。`.goodnotes` 取り込みが `elements` に保存した既存要素は `lww_device_id = ''` として互換に扱います。
- **PWA 注釈 UI（実装済み）**: ビューアのページ画像に確定層・描画中層の2枚の Canvas を重ね、ペン・マーカー・テキスト・画像・消しゴムを提供します。画像は画像ボタンのファイル選択（`image/png`・`image/jpeg`・`image/webp`）と貼り付けボタン、通常の `paste` イベントから追加できます。貼り付けボタンは `navigator.clipboard.read()` で画像を探し、無ければ `text/plain` を読み、対応しない環境では `readText()` を試します。入力欄・インラインエディタ内のペーストは通常の挙動のままです。追加した画像は `assets/<sha256>` から読み込んで Canvas に描画し、読み込み中・失敗時は既存の枠を表示します。画像はアスペクト比を保ってページの80%以内に中央配置し、複数画像は順にずらします。テキストの貼り付けは現在のフォント・サイズ・色（配置は左）で折り返し幅と高さを計算し、ページ中央付近へ複数行のまま配置します。画像も既存の選択枠・移動・削除・取り消し・ops 同期に乗せます。色・太さ・フォントサイズを選べ、テキストは内容・位置・サイズ・色・フォントサイズ・配置を編集できます。Pointer Events の筆圧・傾きを点に持たせ（傾きは任意の4/5要素として保存し、線幅にも反映）、`getCoalescedEvents()` を取り込み、`getPredictedEvents()` は表示先端だけに使います。Apple Pencil や S Pen は `pointerType=pen` として届くため、最初のペン入力でデバイスセッションをペン検出済みにし、設定「一般」の「ペン使用時は指で描かない（スタイラス優先）」（既定 ON、localStorage `nekono-stylus-priority`）が有効なら、以降の指（`pointerType=touch`）による描画・消去とテキストの新規作成を無言で無視します。汎用静電容量式ペンは指と同じ `pointerType=touch` で届き区別できません。指は手のひらツールのパン・スワイプ、2本指のピンチ・パン、UI 操作、既存テキストの選択・移動に使えます。マウスは従来どおり描画でき、設定を OFF にすると指でも描画・消去できます。Canvas は `touch-action: none` です。ストロークは確定時に点を間引いて二次ベジェで表示し、1操作として `POST /ops` に送ります。端末 ID は `POST /devices` で登録して localStorage に保持し、LWW の counter/hash を付与します。取り消し・やり直しは端末内スタックから逆操作を送り、`applied` / `stale` / `duplicate` の結果に応じて表示を合わせます（`stale` 時はページスナップショットを再取得）。WS/SSE は使わず、ページ読み込み時の `annotation_cursor` と `element_lww` を起点に `GET /changes?since=<cursor>` で差分をポーリング（8秒ごと、focus / visibility / online 時にも実行）し、LWW で統合します。端末登録失敗やネットワーク・5xx の同期失敗は指数バックオフ（0.5秒〜30秒）で再試行し、未登録 `device_id` の 400 は端末を再登録して再送します。恒久的な4xxは失敗件数として可視化し、後続の操作へ進みます。ログアウト時はエディタを破棄してポーリング・イベントリスナー・タイマーを停止します。
- **注釈付き PDF 書き出し（実装済み）**: ペン・マーカー・テキスト・画像の注釈をページ背景へ合成します。DB の左上原点・y 下向き座標を PDF の左下原点へ変換し、テキストはフォントの ascent を足したベースライン位置へ描画します。ペンは筆圧・傾きに応じた線幅で二次ベジェを描き、マーカーは半透明と乗算ブレンド、テキストは `frame`・`font`・`font_size`・`color`・`align` に従って実フォントで描画し、`frame` でクリップします。合成テストでは取り込みから書き出し・ラスタライズまでと上下反転がないことを確認します。
- **今後のスライス**: 目次の編集 API、OCR テキスト層の修正 API はまだ実装していません。
