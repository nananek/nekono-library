#!/usr/bin/env python3
"""Regenerate rashomon.pdf from public-domain Aozora Bunko text."""
from pathlib import Path

HERE = Path(__file__).resolve().parent

PARAGRAPHS = [
    "羅生門",
    "芥川龍之介",
    "ある日の暮方の事である。一人の下人が、羅生門の下で雨やみを待っていた。",
    "広い門の下には、この男のほかに誰もいない。ただ、所々丹塗の剥げた、大きな円柱に、蟋蟀が一匹とまっている。羅生門が、朱雀大路にある以上は、この男のほかにも、雨やみをする市女笠や揉烏帽子が、もう二三人とありそうなものである。",
    "しかれども、この日この時、この二三人の外に、羅生門の下で雨やみを待っていたものは、一人もなかった。なぜかというと、ここ二三年来、京都には、地震とか辻風とか火事とか饑饉とか云う災がつづいて起こった。そこで洛中のさびれ方は一通りではない。旧記によると、仏像や仏具を打砕いて、その丹がついたり、金や銀の光を放ったりする木片を路面に積み重ねて、薪の代りに売っていたと云う事である。洛中にいないものは、この蠢動を、まるで路地に落ちている木の葉のように、見ていた。",
    "しかし、この男は、その災を蒙った一人であった。この男は、羅生門の下で雨やみを待っていた。",
]

PAGE_W, PAGE_H = 595, 842
MARGIN_X, TOP_Y, LINE_H, FONT_SIZE = 50, 790, 22, 12
CHARS_PER_LINE = 34


def wrap(text: str, width: int = CHARS_PER_LINE) -> list[str]:
    if len(text) <= width:
        return [text]
    lines = []
    for i in range(0, len(text), width):
        lines.append(text[i : i + width])
    return lines


def utf16be_hex(text: str) -> str:
    return text.encode("utf-16-be").hex().upper()


def build_pdf() -> bytes:
    lines: list[str] = []
    for p in PARAGRAPHS:
        lines.extend(wrap(p))
        lines.append("")

    lines_per_page = int((TOP_Y - 60) // LINE_H)
    pages = [lines[i : i + lines_per_page] for i in range(0, len(lines), lines_per_page)]

    objects: list[tuple[int, bytes]] = []
    n = len(pages)
    font_num = 3 + 2 * n
    desc_num = font_num + 1
    fd_num = font_num + 2
    kids = " ".join(f"{3 + 2 * i} 0 R" for i in range(n))

    objects.append((1, b"<< /Type /Catalog /Pages 2 0 R >>"))
    objects.append((2, f"<< /Type /Pages /Kids [{kids}] /Count {n} >>".encode()))
    for i, page_lines in enumerate(pages):
        page_num = 3 + 2 * i
        content_num = 4 + 2 * i
        page_dict = (
            f"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 {PAGE_W} {PAGE_H}] "
            f"/Contents {content_num} 0 R "
            f"/Resources << /Font << /F1 {font_num} 0 R >> >> >>"
        )
        objects.append((page_num, page_dict.encode()))
        commands = []
        y = TOP_Y
        for line in page_lines:
            if line:
                commands.append(f"BT /F1 {FONT_SIZE} Tf {MARGIN_X} {y} Td <{utf16be_hex(line)}> Tj ET")
            y -= LINE_H
        stream = ("\n".join(commands) + "\n").encode()
        objects.append(
            (
                content_num,
                f"<< /Length {len(stream)} >>\nstream\n".encode() + stream + b"endstream",
            )
        )
    objects.append(
        (
            font_num,
            b"<< /Type /Font /Subtype /Type0 /BaseFont /HeiseiMin-W3 /Encoding /UniJIS-UCS2-H "
            + f"/DescendantFonts [{desc_num} 0 R] >>".encode(),
        )
    )
    objects.append(
        (
            desc_num,
            b"<< /Type /Font /Subtype /CIDFontType0 /BaseFont /HeiseiMin-W3 "
            b"/CIDSystemInfo << /Registry (Adobe) /Ordering (Japan1) /Supplement 6 >> "
            + f"/FontDescriptor {fd_num} 0 R /DW 1000 >>".encode(),
        )
    )
    objects.append(
        (
            fd_num,
            b"<< /Type /FontDescriptor /FontName /HeiseiMin-W3 /Flags 6 "
            b"/FontBBox [-123 -257 1001 910] /ItalicAngle 0 /Ascent 880 /Descent -120 "
            b"/CapHeight 718 /StemV 93 >>",
        )
    )
    objects.sort(key=lambda o: o[0])

    out = bytearray(b"%PDF-1.4\n")
    offsets = {}
    for num, body in objects:
        offsets[num] = len(out)
        out.extend(f"{num} 0 obj\n".encode())
        out.extend(body)
        out.extend(b"\nendobj\n")
    max_num = max(offsets)
    xref = len(out)
    out.extend(f"xref\n0 {max_num + 1}\n0000000000 65535 f \n".encode())
    for num in range(1, max_num + 1):
        out.extend(f"{offsets[num]:010d} 00000 n \n".encode())
    out.extend(
        f"trailer\n<< /Size {max_num + 1} /Root 1 0 R >>\nstartxref\n{xref}\n%%EOF\n".encode()
    )
    return bytes(out)


if __name__ == "__main__":
    (HERE / "rashomon.pdf").write_bytes(build_pdf())
