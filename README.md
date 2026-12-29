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

## テスト

Go のツールチェーンは 1.26 が必要です。CGO を使うため gcc のある環境で実行します。

```sh
cd server
CGO_ENABLED=1 go test ./...
```

外部サービスを使う統合テストは環境変数で有効になります。

```sh
# PostgreSQL + PGroonga (UDS)
LIBRARY_TEST_DATABASE_DSN='host=/path/to/socket user=library dbname=library sslmode=disable' \
  go test ./internal/db ./internal/jobs
# VersityGW (S3 over UDS)
LIBRARY_TEST_S3_SOCKET=/path/to/s3.sock LIBRARY_TEST_S3_ACCESS_KEY=... LIBRARY_TEST_S3_SECRET_KEY=... \
  go test ./internal/storage
```

## M1 の範囲と既知の差分

- PDF の解析・描画は設計書の UniPDF ではなく、版固定した `pdfcpu`（構造・目次・結合・画像からの PDF 生成）、`ledongthuc/pdf`（座標付きテキスト）、`go-fitz`（MuPDF によるページ描画）で実装しています。UniPDF はライセンスキーなしでは実行時に拒否されるためです。
- `.goodnotes` は設計書 §6.3 の記述（type 54/55 のページ順、2/6 の背景、65 の目次 LWW、`search/` の手書き認識、`notes/` の RTF テキストボックス、100 ページ単位チャンク）に沿って Go に移植していますが、実ファイル形式の調査結果そのものがリポジトリに無いため、イベントのフィールド配置は互換ヒューリスティックを含みます。注釈のストローク・画像（`notes/` の field 7 / field 1）は M1 では `elements` に保存していません。
- 書き出しは注釈なし PDF のみです（PDF 原本、`.goodnotes` の背景 PDF 結合、スキャン本は画像からの PDF 生成）。注釈付き書き出しは M2 で実装します。
- ビューアはページめくり・目次・本文/注釈欄・書き出し・アップロード・ログイン/パスキーに対応する最小構成です。オフライン保存とキャッシュの本格対応は M5 の範囲です。
