# nekono-library

PDF・GoodNotes 6（`.goodnotes`）・スキャン本 ZIP を同じ蔵書として管理する電子書籍ライブラリです。設計書は [docs/design.md](docs/design.md) にあります。

現在は M1（サーバー骨格、認証、アップロードと取り込み、検索、ビューア PWA、書き出し PDF）を実装しています。

## 構成

```
server/                    Go 単一バイナリ
  cmd/library-server/      サーバーと CLI
  internal/config/         環境変数 (LIBRARY_* など)
  internal/db/             pgx/v5 と埋め込み SQL マイグレーション
  internal/storage/        BlobStore（ローカル / VersityGW S3 UDS）
  internal/auth/           Argon2id・セッション・WebAuthn パスキー
  internal/api/            /api/v1 と go:embed した PWA
  internal/jobs/           取り込み・書き出し・期限切れ掃除のワーカー
  internal/importer/       中身判定、PDF / .goodnotes / スキャン本 ZIP 解析
  internal/search/         正規化と PGroonga 検索
  internal/web/static/     ビルド不要の ES モジュール PWA
deploy/                    docker compose、Caddyfile、serve.json、.env.example
```

## セットアップ（Docker Compose）

1. `deploy/.env.example` を `deploy/.env` にコピーし、値を埋めます。`.env` は 0600 で管理してください。
2. パスワードハッシュを生成します（平文は保存しません）。

   ```sh
   printf '%s\n' 'your-password' | docker compose -f deploy/docker-compose.yml run --rm -T app hash-password
   ```

   出力された `$argon2id$...` を `LIBRARY_PASSWORD_HASH` に設定します（`$` は Compose の変数展開に注意し、必要なら単一引用符で囲みます）。
3. `docker compose -f deploy/docker-compose.yml up -d --build`

`app`・`db`・`storage` は `network_mode: none` で、共有ボリューム上の UDS だけで通信します。外部ネットワークを持つのは `tailscale` と、そのネットワーク名前空間を共有する `caddy` だけです。

パスキーを失ったときはホストの CLI でパスキーとセッションを消し、パスワードログインに戻せます。

```sh
docker compose -f deploy/docker-compose.yml exec app /usr/local/bin/library-server auth clear-passkeys
```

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

`LIBRARY_USERNAME` か `LIBRARY_PASSWORD_HASH` が未設定・不正な形式のときは起動しません。

## CLI

```sh
library-server hash-password            # 標準入力から読み、Argon2id ハッシュを標準出力へ
library-server auth clear-passkeys      # 全パスキー・セッション・チャレンジを削除
library-server                          # HTTP サーバーとジョブワーカーを起動
```

## Docker イメージ

GitHub Actions で `main` への push と `v*` タグの push 時に `ghcr.io/nananek/nekono-library` へイメージを push します。Pull Request ではビルドのみ行います。

```sh
docker pull ghcr.io/nananek/nekono-library:latest
```

初回 push 後、パッケージは既定で非公開です。公開するにはリポジトリまたはアカウント/Organization の Packages ページで `nekono-library` を開き、Package settings → Danger Zone → Change visibility から `Public` に変更します。

## テスト

Go のツールチェーンは 1.26 が必要です。CGO を使うため gcc のある環境で実行します。GitHub Actions（`.github/workflows/ci.yml`）では、unit テスト（gofmt / go vet / go test）、PGroonga + VersityGW を UDS で立てた統合テスト、Playwright によるブラウザ E2E、`server/Dockerfile` のビルドを実行します。

```sh
cd server
CGO_ENABLED=1 go test ./...
```

外部サービスを使う統合テストは環境変数で有効になります。

```sh
# PostgreSQL + PGroonga (UDS)。Migrate は advisory lock で直列化されるため並列実行のままで通る。
LIBRARY_TEST_DATABASE_DSN='host=/path/to/socket user=library dbname=library sslmode=disable' \
  go test ./internal/db ./internal/jobs ./cmd/library-server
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

`e2e/fixtures/` の小さな PDF とスキャン本 ZIP は `python3 e2e/fixtures/generate_fixtures.py` で再生成できます。

## M1 の範囲と既知の差分

- **PDF エンジンの差分**: 設計書 §4 は UniPDF を指定していますが、UniPDF は有効なライセンスキーが無いと実行時に `unipdf license code required` で拒否されるため、このリポジトリでは AGPL 互換の代替として `pdfcpu`（構造・目次・ページ抽出/結合・画像からの PDF 生成）、`ledongthuc/pdf`（座標付きテキスト）、`go-fitz`（MuPDF によるページ描画）を使用しています。設計書は変更していません。ライセンスキーを用意できる環境では `internal/pdf` と `internal/jobs/export.go` の実装を差し替えられます。
- **`.goodnotes`**: 形式調査メモ（ZIP コンテナ、`index.*.pb` の varint 区切りストリーム、`index.events.pb` のエンベロープ `{1: objectUUID, N: payload}`、type 2/6/30/31/54/55/60/65、UUID 最終バイト +1 のファイル名導出、`attachments/`、`notes/` のバージョンレコード + 要素ペイロードペア）に沿って Go に移植しています。`notes/` のストローク（field 7、`bv41` の生 float32 点列とパックの始点-終点直線近似）、画像（field 1）、テキストボックス（field 8 の RTF）は `elements` テーブルへ保存し、ページ API の `elements` に返します。共有される背景 PDF・画像添付は `fpath` 単位で生バイトをキャッシュし、ZIP 展開と展開バジェット計上は 1 回だけ行います。`search/` のページ別手書き認識は可能与えられた UUID からページ対応を推定し、対応不能な場合は順序フォールバックと警告を残します。実サンプル `.goodnotes` fixture はリポジトリに含めていないため、検証は形式メモに沿った合成 fixture で行っています。
- **書き出し**: 注釈なし PDF のみです。PDF 原本・スキャン本・`.goodnotes` の各経路で、DB の目次ツリーを PDF のしおり（TOC）として書き込みます（DB が空なら元のしおりを除去）。`.goodnotes` は背景 PDF の参照ページだけをページ単位で抽出して順番どおり結合し、画像背景も混在順に結合します。注釈付き書き出しは M2 で実装します。
- **アップロード**: 通常のチャンクは S3 マルチパートで `uploads/<id>` に向けて組み立て、任意オフセットの小チャンクは `uploads/<id>` オブジェクト自体に Read-Modify-Write で永続化します（`app-cache` には依存しません）。途中でモードを切り替える場合は既存マルチパートを完了してオブジェクト化します。再起動後も `complete` できます。連続追記はシーク可能な一時ファイル経由で書き戻し、重複レンジの再送は完了時に区間の和集合で検証します。
- **スキャン本**: 宣言寸法と実画像寸法の不一致は警告（ジョブ結果の `warnings` とログ）に留めます。ZIP の実展開合計サイズも読みながら再検証します。ページ画像 API は `w` に応じて縮小描画し `app-cache` にキャッシュします。
- **PWA**: 蔵書一覧の検索は `/api/v1/search`（PGroonga）を使い、スニペットと `viewer_url` を表示します。オフライン保存とキャッシュの本格対応は M5 の範囲です。
