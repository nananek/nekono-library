# PDF test fixture

`rashomon.pdf` は `generate_rashomon.py` で生成した1ページの日本語 PDF です。

## 出典とライセンス

- 本文: 芥川龍之介「羅生門」（青空文庫、著作権切れ・パブリックドメイン）の冒頭抜粋。
  - 底本: 芥川龍之介全集2（ちくま文庫）
  - 青空文庫: https://www.aozora.gr.jp/cards/000879/files/127_15260.html
- 組版: 上記スクリプトで独自に生成。文字列は PDF の基本フォント `HeiseiMin-W3`（Adobe-Japan1 標準フォント）を `UniJIS-UCS2-H` エンコーディングで参照しており、フォントファイル自体は同梱・再配布していません。
- 目的: `ledongthuc/pdf` が `UniJIS-UCS2-H` の生 UTF-16BE 文字列を返す経路と、MuPDF 同梱ビルドで CJK フォントが欠ける経路を再現する回帰テスト用。
