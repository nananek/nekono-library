#!/usr/bin/env python3
"""Regenerate the small deterministic E2E fixtures (scan-book.zip and sample.pdf)."""
import json
import struct
import zlib
import zipfile
from pathlib import Path

HERE = Path(__file__).resolve().parent


def png_bytes(width: int, height: int, rgb: tuple[int, int, int]) -> bytes:
    raw = bytearray()
    row = b"\x00" + bytes(rgb) * width
    for _ in range(height):
        raw.extend(row)

    def chunk(kind: bytes, data: bytes) -> bytes:
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data) & 0xFFFFFFFF)

    ihdr = struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0)
    return b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", ihdr) + chunk(b"IDAT", zlib.compress(bytes(raw), 9)) + chunk(b"IEND", b"")


def build_pdf(pages: list[str]) -> bytes:
    objects: list[tuple[int, bool, str]] = []
    n = len(pages)
    font_num = 3 + 2 * n
    kids = " ".join(f"{3 + 2 * i} 0 R" for i in range(n))
    objects.append((1, False, "<< /Type /Catalog /Pages 2 0 R >>"))
    objects.append((2, False, f"<< /Type /Pages /Kids [{kids}] /Count {n} >>"))
    for i, text in enumerate(pages):
        page_num = 3 + 2 * i
        content_num = 4 + 2 * i
        objects.append((page_num, False, f"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents {content_num} 0 R /Resources << /Font << /F1 {font_num} 0 R >> >> >>"))
        content = f"BT /F1 24 Tf 72 700 Td ({text}) Tj ET\n"
        objects.append((content_num, True, content))
    objects.append((font_num, False, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"))
    objects.sort(key=lambda o: o[0])
    out = bytearray(b"%PDF-1.4\n")
    offsets = {}
    for num, stream, body in objects:
        offsets[num] = len(out)
        out.extend(f"{num} 0 obj\n".encode())
        if stream:
            data = body.encode()
            out.extend(f"<< /Length {len(data)} >>\nstream\n".encode())
            out.extend(data)
            out.extend(b"endstream")
        else:
            out.extend(body.encode())
        out.extend(b"\nendobj\n")
    max_num = max(offsets)
    xref = len(out)
    out.extend(f"xref\n0 {max_num + 1}\n0000000000 65535 f \n".encode())
    for num in range(1, max_num + 1):
        out.extend(f"{offsets[num]:010d} 00000 n \n".encode())
    out.extend(f"trailer\n<< /Size {max_num + 1} /Root 1 0 R >>\nstartxref\n{xref}\n%%EOF\n".encode())
    return bytes(out)


def main() -> None:
    # Scan book ZIP (nekono-library-scan/1) with two pages and searchable OCR text.
    meta = {
        "format": "nekono-library-scan/1",
        "title": "E2E スキャン本",
        "author": "E2E 著者",
        "language": "ja",
        "dpi": 72,
        "tags": ["fixture-scan"],
        "folder": "Fixtures/スキャン",
        "pages": [
            {
                "file": "pages/0001.png",
                "text": "e2e-searchterm 最初のページの本文",
                "words": [[0, 14, 4, 8, 56, 16]],
                "width_pt": 64.0,
                "height_pt": 96.0,
            },
            {
                "file": "pages/0002.png",
                "text": "2ページ目の本文",
                "width_pt": 64.0,
                "height_pt": 96.0,
            },
        ],
        "outline": [
            {"title": "第1章 検索対象", "page": 1, "children": []},
            {"title": "第2章 次のページ", "page": 2, "children": []},
        ],
    }
    with zipfile.ZipFile(HERE / "scan-book.zip", "w", compression=zipfile.ZIP_DEFLATED) as zf:
        zf.writestr("meta.json", json.dumps(meta, ensure_ascii=False, indent=2))
        zf.writestr("pages/0001.png", png_bytes(64, 96, (230, 220, 200)))
        zf.writestr("pages/0002.png", png_bytes(64, 96, (200, 220, 230)))

    pdf = build_pdf([
        "e2e-pdf-term Searchable PDF page one",
        "Second PDF page",
    ])
    (HERE / "sample.pdf").write_bytes(pdf)

    many = build_pdf([f"Rapid page {i + 1}" for i in range(8)])
    (HERE / "many-pages.pdf").write_bytes(many)

    twenty = build_pdf([f"Rapid page {i + 1}" for i in range(20)])
    (HERE / "twenty-pages.pdf").write_bytes(twenty)

    evict_b = build_pdf([f"Eviction book B page {i + 1}" for i in range(2)])
    (HERE / "evict-b.pdf").write_bytes(evict_b)


if __name__ == "__main__":
    main()
