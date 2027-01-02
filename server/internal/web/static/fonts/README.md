# Web フォント

このディレクトリにはフォントのバイナリを git にコミットせず、Docker イメージのビルド時に [google/fonts](https://github.com/google/fonts) リポジトリの固定コミット `d50d12f162efc7bde4ce60f64b03949c56c9f317` から取得したファイルを配置します。

- `NotoSansJP.ttf`: `ofl/notosansjp/NotoSansJP[wght].ttf`（variable font）
- `NotoSerifJP.ttf`: `ofl/notoserifjp/NotoSerifJP[wght].ttf`（variable font）
- `OFL-NotoSansJP.txt`: `ofl/notosansjp/OFL.txt`
- `OFL-NotoSerifJP.txt`: `ofl/notoserifjp/OFL.txt`
- `MPLUSRounded1c-Regular.ttf`: `ofl/mplusrounded1c/MPLUSRounded1c-Regular.ttf`
- `MPLUSRounded1c-Bold.ttf`: `ofl/mplusrounded1c/MPLUSRounded1c-Bold.ttf`
- `OFL-MPLUSRounded1c.txt`: [coz-m/MPLUS_FONTS](https://github.com/coz-m/MPLUS_FONTS) の固定コミット `eb604901d6f04b6f7f2a84b0378c58df84a9dba6` の `OFL.txt`

Noto Sans JP / Noto Serif JP / M PLUS Rounded 1c は SIL Open Font License 1.1（OFL-1.1）で配布されています。Docker イメージ内では `/fonts/NotoSansJP.ttf`、`/fonts/NotoSerifJP.ttf`、`/fonts/MPLUSRounded1c-Regular.ttf`、`/fonts/MPLUSRounded1c-Bold.ttf` として配信し、ライセンスファイルも `/fonts/OFL-NotoSansJP.txt`、`/fonts/OFL-NotoSerifJP.txt`、`/fonts/OFL-MPLUSRounded1c.txt` で同梱・配信されます。`google/fonts` の `mplusrounded1c` ディレクトリには `OFL.txt` が無いため、M PLUS Rounded 1c のライセンスは上流の `coz-m/MPLUS_FONTS` の固定コミットから取得します。

取得は `server/Dockerfile` の build stage と `server/scripts/fetch-fonts.sh` で行い、取得したフォントとライセンスの SHA-256 を検証します。ハッシュ不一致やダウンロード失敗時はビルドや取得スクリプトを失敗させます。`fetch-fonts.sh` は一時ディレクトリで検証に成功してから最終配置先へ置き換え、失敗時は既存ファイルを変更しません。

ライセンス全文は `server/internal/web/static/licenses/` にも静的ファイル（`OFL-NotoSansJP.txt`、`OFL-NotoSerifJP.txt`、`OFL-MPLUSRounded1c.txt`、`AGPL-3.0.txt`）として同梱し、設定画面の「ライセンス表記」で表示します。
