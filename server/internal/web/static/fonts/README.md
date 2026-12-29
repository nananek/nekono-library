# Web フォント

このディレクトリにはフォントのバイナリを git にコミットせず、Docker イメージのビルド時に [google/fonts](https://github.com/google/fonts) リポジトリの固定コミット `d50d12f162efc7bde4ce60f64b03949c56c9f317` から取得したファイルを配置します。

- `NotoSansJP.ttf`: `ofl/notosansjp/NotoSansJP[wght].ttf`（variable font）
- `NotoSerifJP.ttf`: `ofl/notoserifjp/NotoSerifJP[wght].ttf`（variable font）
- `OFL-NotoSansJP.txt`: `ofl/notosansjp/OFL.txt`
- `OFL-NotoSerifJP.txt`: `ofl/notoserifjp/OFL.txt`

Noto Sans JP / Noto Serif JP は SIL Open Font License 1.1（OFL-1.1）で配布されています。Docker イメージ内では `/fonts/NotoSansJP.ttf`、`/fonts/NotoSerifJP.ttf` として配信し、ライセンスファイルも `/fonts/OFL-NotoSansJP.txt`、`/fonts/OFL-NotoSerifJP.txt` で同梱・配信されます。

取得は `server/Dockerfile` の build stage で行い、ダウンロード失敗時はビルドを失敗させます。

ライセンス全文は `server/internal/web/static/licenses/` にも静的ファイル（`OFL-NotoSansJP.txt`、`OFL-NotoSerifJP.txt`、`AGPL-3.0.txt`）として同梱し、設定画面の「ライセンス表記」で表示します。
