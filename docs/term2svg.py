"""Turns terminal output with ANSI colors (stdin) into an SVG window (stdout).
Block characters become rectangles, so QR codes stay scannable."""
import re, sys
from html import escape

W, H, X, Y = 8.4, 17, 24, 62  # cell size, origin
FG, BG = "#c9d1d9", "#16161e"
COLORS = {"32": "#3fb950", "33": "#d29922", "36": "#56d4dd"}
lines = sys.stdin.read().rstrip("\n").split("\n")
rects, texts, cols = [], [], 0


def rect(x, y, w, h, fill):
    rects.append(f'<rect x="{x:g}" y="{y:g}" width="{w:g}" height="{h:g}" fill="{fill}"/>')


fg, bg, style = FG, None, set()
for row, line in enumerate(lines):
    col, y = 0, Y + row * H
    for part in re.split(r"(\x1b\[[0-9;:]*m)", line):
        if part.startswith("\x1b["):
            codes = part[2:-1].replace(":", ";").split(";")
            while codes:
                c = codes.pop(0)
                if c in ("", "0"):
                    fg, bg, style = FG, None, set()
                elif c in ("38", "48"):
                    kind = codes.pop(0)
                    n = [int(codes.pop(0)) for _ in range(3 if kind == "2" else 1)]
                    color = "#%02x%02x%02x" % tuple(n) if kind == "2" else {16: "#000000", 231: "#ffffff"}[n[0]]
                    fg, bg = (color, bg) if c == "38" else (fg, color)
                elif c == "39":
                    fg = FG
                elif c == "49":
                    bg = None
                elif c in ("1", "2"):
                    style.add(c)
                elif c in COLORS:
                    fg = COLORS[c]
            continue
        x = X + col * W
        if bg and part:
            rect(x, y, len(part) * W, H, bg)
        for run in re.finditer(r"█+|▀+|▄+", part):
            top = y + H / 2 if run[0][0] == "▄" else y
            rect(x + run.start() * W, top, len(run[0]) * W, H if run[0][0] == "█" else H / 2, fg)
        for run in re.finditer(r"[^ █▀▄]+(?: [^ █▀▄]+)*", part):
            attrs = ' font-weight="bold"' * ("1" in style) + ' opacity="0.6"' * ("2" in style)
            texts.append(
                f'<text x="{x + run.start() * W:g}" y="{y + 13}" textLength="{len(run[0]) * W:g}" fill="{fg}"{attrs}>{escape(run[0])}</text>'
            )
        col += len(part)
        cols = max(cols, col)

w, h = X * 2 + cols * W, Y + len(lines) * H + 20
print(f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {w:g} {h:g}" font-family="ui-monospace,SFMono-Regular,Menlo,Consolas,monospace" font-size="14">')
print(f'<rect width="{w:g}" height="{h:g}" rx="10" fill="{BG}"/>')
for i, c in enumerate(("#ff5f57", "#febc2e", "#28c840")):
    print(f'<circle cx="{24 + i * 20}" cy="24" r="6" fill="{c}"/>')
print('<g shape-rendering="crispEdges">' + "".join(rects) + "</g>")
print("\n".join(texts) + "\n</svg>")
