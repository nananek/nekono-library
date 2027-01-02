# 取り込み形式の詳細

本書は `docs/design.md` の補足として、GoodNotes 6 の `.goodnotes` とスキャン本 ZIP の取り込み仕様をまとめます。ここにない方針は設計書を参照してください。

## 1. GoodNotes 6（`.goodnotes`）

- ファイルは ZIP コンテナです。`index.events.pb` は varint 区切りのストリームで、各レコードは `{1: objectUUID, N: payload}` のエンベロープを持ちます。
- 主なイベントは次のとおりです。
  - type 30: 元ファイル名、type 31: タイトル、type 60: 言語
  - type 2: ページオブジェクト（ページ UUID、背景オブジェクト UUID、元 PDF ページ番号、ページ寸法）
  - type 6: 添付オブジェクト（PDF または画像のチャンク情報、開始ページ、ページ数）
  - type 54: ページ順のエントリ（順序キーは文字列昇順）、type 55: 削除エントリ
  - type 65: 目次項目（LWW で最新のタイトル・対象を採用）
- 背景は type 2 → type 6 → `attachments/` のファイルを解決します。PDF 添付はチャンク分割を考慮し、元 PDF のページ番号からチャンク内のページを特定します。ページごとに画像化して `assets/<sha256>` へ保存し、PDF チャンク自体は保存しません。
- 画像添付は JPEG/PNG/WebP の元の画素寸法・形式を尊重し、`assets/<sha256>` へ保存します。EXIF の向きと JPEG の向き情報は取り込み時に反映します。
- 本文は埋め込み PDF のテキスト層から取り、`search/` の手書き認識結果とテキストボックスの RTF・field 21/32 テキストを加えます。手書き認識の行は `✍` を付けます。
- 注釈は `notes/<entryUUID の最終バイト + 1>` のレコードから取り込みます。対象はストローク（field 7、`bv41` とパック形式の近似）、画像（field 1）、テキストボックス（field 8 の RTF と field 21 で包まれた field 32 テキスト）です。
- テキストボックスのスタイルは RTF から読み取ります。`font_size` は `\fsN` の半ポイント値を 2 で割って GoodNotes 寸法に戻し、6/11 を掛けた PDF pt です。field 10 は余白なので使いません。`\fs` が無い場合だけ field 27 を半ポイント値として使い、それも無ければ GoodNotes の既定 12pt を使います。field 8 の `frame` は field 2 の外側パディング込み枠ではなく、field 3 の内側テキスト枠（左上座標、6/11 倍）をそのまま使います。field 3 を中心座標として `x - w/2, y - h/2` に補正するのは画像（field 1）など他要素の読み方で、field 8 テキストには適用しません。field 3 が無い・protobuf として壊れている・非有限値・幅や高さが 0 以下・範囲外の場合は field 2 にフォールバックし、両方不正なら要素をスキップします。
- テキスト色は `\colortbl` と `\cfN` から RGB を 0〜1・alpha 1 で取り、未指定は黒です。field 4 はテキスト色に使いません。配置は `\ql`・`\qc`・`\qr` を left/center/right に対応させ、`\qj` は left にします。
- フォント名は `\fonttbl` の現在 `\fN` から読み、HiraMaru・Hiragino Maru・ヒラギノ丸・丸ゴ・Rounded などを `rounded`、Mincho・HiraMin・Serif・Times・明朝などの明朝系を `serif`、それ以外を `sans` にします。複数 run がある場合は空白を除いた表示文字数が最も多い run のスタイルを採用し、同数なら先頭の run を使います。
- GoodNotes 6 の新しいテキスト要素は field 21 のラッパーに入り、本体は field 32 です。外側の左上位置は field 20.1、余白は field 32.10、内側のサイズは field 32.2 から取ります。GoodNotes は外側パディング込み枠ではなく内側テキスト枠に描画するため、text 要素の `frame` は `[x + left, y + top, innerW, innerH] * 6/11` です。field 21.2.1 は外側幅（`innerW + left + right`）で、内側幅が無い場合のフォールバックにだけ使います。field 32.10 は `[left, top, right, bottom]` とみなし、余白は非負（0 以上、寸法上限以内）でなければ要素を拒否します（同梱 fixture は四辺同値のため、順序は実データで未確定の前提です）。
- field 32 の本文は field 32.1.2 の `bv41` ブロックです。先頭 `bv41`、展開後サイズと圧縮後サイズの uint32 LE、LZ4 ブロック、末尾 `bv4$` の構成で、展開後は repeated field 1 のラン列です。各ランの field 1 が UTF-8 テキスト、field 2 の field 3 が文字色 RGBA（未指定は黒）、field 5 がテキストに付いたマーカー色 RGBA、field 30 がフォント名、field 40 がサイズ（GoodNotes 内部単位、6/11 を掛けて PDF pt）です。フィールド 3/5 は `{1: R, 2: G, 3: B, 4: A}` で、alpha 未指定は 1、色チャネル未指定は 0 です。フォントは field 8 と同じ名前判定、複数ランは同一スタイル（フォント名・サイズ・文字色・マーカー色）を集計し、空白を除いた表示文字数が最大のスタイルを採用します。同数なら先頭のスタイルを採ります。
- field 32 の LZ4 展開は 1 要素 1 MiB、アーカイブ全体で 8 MiB、要素数 4096 までに制限します。要素数 4096 は field 32 テキスト要素と生成する f5 マーカー要素の合計で、marker も 1 要素として予算を消費します。展開は試行前に宣言サイズを予算へ計上し、失敗しても戻しません。不正なヘッダや空圧縮は割り当て前に拒否し、展開出力は宣言サイズを先に確保せず伸長します。テキスト要素の予算超過時はその要素をスキップし、marker 予算超過時は残りの marker を省略して警告を残します。入れ子メッセージは各 64 フィールドまで、ラン数は 1024、1 ランのテキストは 256 KiB、フォント名は 256 バイトまでです。frame と font_size は非有限値や範囲外（寸法 100000 pt 超など）を拒否します。
- field 32 には配置（align）の実フィールドがないため、align は常に `left` として扱います。文字色はランの field 3 を text 要素の `color` に反映し、未指定は黒です。field 5 があるランを含むテキスト要素は、マーカー要素を別途生成してテキスト要素と分けます。マーカーは既存の stroke 契約（`tool: "marker"`、色 = field 5、横線2点）で、テキスト要素の直前に置きます。範囲は text の内側 `frame` の左上を起点に、先頭・末尾の空白を除いた表示テキスト上のラン文字範囲から算出します。text 要素は単一の `font_size` しか持たずビューア・PDF 書き出しも全文字をそのサイズで描画するため、文字幅の概算は text の `font_size` を基準にします（混在フォントサイズのランでも描画に使う単一サイズに合わせます）。改行と frame 幅での自動折り返しはビューアの `wrapText` と同様に行を分割し、各行について CJK・全角を `1em`、ASCII など狭い文字を約 `0.5em`、空白を約 `0.3em`、改行とタブを `0` として幅を累積します。マーカーは行ごとに x1/x2 と y を計算し、行ごとの stroke を生成します。内側 frame の右端を超える部分は右端でクリップします。混在サイズのランでは GoodNotes 実 PDF の帯（Test2 実測: 右端 507.8pt、内側枠右端 524.9pt）より短くなりますが、これは本アプリが単一 `font_size` で描画するテキスト幅に一致させた結果です。帯の太さは単一行では内側 frame の高さ、複数行では行送り `1.25 * font_size` を基準にし、内側 frame の高さを上限とします。参考 PDF の塗り rounded rect（Test2 実測: 高さ 22.09pt、内側 frame 高さ 22.36pt）を丸キャップの横線で近似したもので、形状は完全一致しません。テキスト要素側にマーカー書式は持たせません。
- `bv41` の生ストロークは `vA(f)` 以降で座標域 10〜1300 の float32 `(x, y)` を探し、直前の点からマンハッタン距離 50 以内の次の点を 80 バイト窓で再同期しながら連結します。パック形式は始点と終点が読める場合だけ直線近似し、点が 2 点未満の退化ブロブや座標が取れないストロークは要素を生成しません。
- 形式解析で例外が出たページは警告を残してスキップし、取り込み全体は継続します。共有される添付ファイルは展開バジェットを共有し、1回だけ読み込みます。

### 1.1 注釈付き PDF 書き出しとの対応

`.goodnotes` 取り込みで保存した `elements` は、そのまま注釈付き PDF 書き出しの入力になります。ストロークは `pen` / `marker` の種別・色（`color[3]` が 1 未満なら marker）・幅・点列、テキストボックスは field 8 の RTF または field 21/32 由来の `text`・`frame`・`font`（sans/serif/rounded）・`font_size`（PDF pt）・`color`・`align`、画像は `attachment` の sha256 と `frame` を使います。書き出しはページ順と要素順を保ち、背景のページ画像の上にベクターで重ねます。field 32 の field 5 マーカーは text 要素の直前の marker stroke として保存されるため、テキストがマーカーの上に描画されます。DB では `elements.render_order` に取り込み配列順を保存し、ページ要素の取得と書き出しは `render_order ASC, updated_at ASC, elem_id ASC` で並べます。migration 006 は既存行の `render_order` を `book_id, page_idx` ごとに `updated_at ASC, elem_id ASC` の 1 始まりの行番号で backfill するため、移行前から存在する要素も更新で順序が変わりません。注釈追加の新規要素と削除済み要素の再追加は同じページの最大 `render_order` + 1 で最前面に置き、既存要素の更新は順序を維持します。

`.goodnotes` への書き戻しは行いません。リポジトリには小さな固定 fixture（`server/internal/importer/testdata/` の `goodnotes-textbox`・`goodnotes-highlights`・`goodnotes-test2` の `.goodnotes` と書き出し PDF）を同梱し、通常のテストで構造と寸法を検証します。`goodnotes-test2` は 1 ページ A4 で、空白 PDF 添付を画像化した背景、JPEG 添付の field 1 画像要素、field 32 テキスト 3 件（内側 frame 起点で描画テキスト幅に合わせた帯が分離された「サルの自撮りはパブリックドメインらしい」、f3 の赤文字でマーカーなしの「まじか！」、既定黒の LOREM）、既存の field 7 ストロークとテキスト由来マーカーを含みます。

## 2. スキャン本 ZIP

`source_kind=images` として取り込みます。ZIP ルートの `meta.json` に `"format": "nekono-library-scan/1"` が必要です。

```
book.zip
  meta.json
  pages/0001.jpg
  pages/0002.png
  ocr/0001.txt
  ocr/0002.txt
```

`meta.json` の例を次に示します。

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

- `format`、`title`、`pages` は必須で、`pages` は1件以上必要です。
- 各ページは `file` が必須で、`text` または `text_file` のどちらか、任意で `words` と `width_pt`/`height_pt` を持ちます。`words` は `[文字オフセット, 文字数, x, y, w, h]`（PDF pt）です。
- `width_pt`/`height_pt` がないページは、画素数と `dpi`（既定 72）から pt を計算します。宣言寸法と実画像寸法の差は警告に留めます。
- `outline` は入れ子で持ち、`page` は 1 始まりです。`tags`、`folder`、`cover` は任意で、`cover` がなければ1ページ目を表紙にします。未知のフィールドは `books.meta` に残します。
- ページ画像は JPEG・PNG・WebP を受け付け、元の画素寸法と形式のまま `assets/<sha256>` へ保存します。WebP もデコードして検証し、画素数には上限を設けます。
- ZIP はエントリ数、展開後の合計サイズ、1ファイルのサイズに上限を設け、`..`、絶対パス、シンボリックリンク、重複エントリ、不正なパスを拒否します。画像が存在しない、デコードできない、画素数が上限を超える場合は取り込みを失敗させます。
- OCR テキストと単語 bbox は `pages.text`、`pages.search_text`、`pages.words` に保存し、PGroonga で検索します。テキストのないページは検索対象外です。

## 3. 画像注釈アセット

画像注釈で使う画像は `POST /api/v1/books/{id}/assets` に画像 body を送って登録します。認証必須で、最大 20MiB です。Content-Type と先頭バイトの magic から PNG・JPEG・WebP を判定し、`image.Decode` で実際にデコードできることと画素数上限を確認してから、SHA-256 を計算して `assets/<sha256>` に元バイトのまま保存します。返す JSON は `{attachment, width_px, height_px, content_type}` です。

`GET /api/v1/books/{id}/assets/{sha256}` は認証付きで保存済み画像を配信します。`Content-Type` は保存画像の形式に合わせ、`Cache-Control: private, max-age=31536000, immutable` と `ETag` を返します。同じ内容は同じ `attachment` になるため、画像注釈の `elements` は `attachment` に SHA-256、`frame` に PDF pt の位置と大きさを保存します。WebP は透過を保ったまま PDF 書き出し時に RGB と SMask へデコードされます。
