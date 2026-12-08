#!/usr/bin/env python3
"""Build the product guide(s) served in this repo's web UI.

Every guide-site/*.md with front matter is one guide (the guide lives
outside docs/, which this fork keeps for its own notes). The page text is
that Markdown file (a repo doc like any other); the screenshots are WebP
files in the guide's `shots` directory. The output is a same-origin page
with no inline script or style, so it passes the product's
Content-Security-Policy:

  <out>/index.html   the whole page (links guide.css)
  <out>/body.html    the same content as a fragment, for a page that wraps
                     it in the product's own layout
  <out>/guide.css    styles, all under .guide
  <out>/guide.stamp  sha256 of every source and output (repo-relative paths)

  python3 guide-site/build.py           rebuild every guide
  python3 guide-site/build.py --check   exit 1 when a served guide is
                                             older than its sources

The repo's own test reads guide.stamp the same way, so a guide whose text,
screenshots, builder or listed source docs changed without a rebuild fails
the tests. Standard library only.

Front matter (between --- lines at the top of the .md):
  title    page title and <h1>
  kicker   the small line above the title
  out      output directory (repo-relative)
  shots    screenshot directory (repo-relative; only .webp, every file used)
  img_url  URL prefix the product serves the shots under
  twin     label above a ```twin block (default "Same from a shell")
  sources  comma-separated repo docs this guide follows; changing one
           without rebuilding makes the guide stale
  home     optional "back" link: URL|text

Body syntax (a small, fixed Markdown subset):
  ## 1. Title {#id}     chapter (numbered steps take the "1." prefix)
  ### Title             a step card, until the next ###, #### or ##
  #### Title            a plain sub-heading (ends a card)
  Page: /path           the card's location line
  What: ... / Why: ...  the card's two columns
  ![caption](file.webp "source"){.narrow}   a screenshot; source "test
                        data" is marked as such, any other as live
  ```twin ... ```       the command-line twin, under the `twin` label
  ``` ... ```           a plain preformatted block
  > ...                 a call-out box (### inside it is its heading)
  - item                a bullet list
  | a | b |             a table (first row is the header)
  inline: **bold**, `code`, [text](url)
"""
import hashlib
import html
import os
import re
import struct
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(HERE)

CSS = '''.guide{--g-bg:#f7f8fa;--g-fg:#14171c;--g-muted:#5b6370;--g-card:#fff;--g-line:#e3e6eb;--g-accent:#1f5fd1;--g-code:#eef1f5;--g-chip:#e8effc;--g-warn:#b42318;--g-ok:#1a7f45;
color:var(--g-fg);font:16px/1.55 system-ui,-apple-system,"Segoe UI",Roboto,sans-serif;max-width:1040px;margin:0 auto;padding:24px 16px 80px;box-sizing:border-box}
@media (prefers-color-scheme: dark){.guide{--g-bg:#111418;--g-fg:#e8eaee;--g-muted:#9aa3b0;--g-card:#1a1e24;--g-line:#2b313a;--g-accent:#7aa7ff;--g-code:#232831;--g-chip:#1f2a3d;--g-warn:#ff8a80;--g-ok:#6fd39a}}
body.guide-page{margin:0;background:#f7f8fa}
@media (prefers-color-scheme: dark){body.guide-page{background:#111418}}
.guide *{box-sizing:border-box}
.guide h1{font-size:1.9rem;margin:.2em 0}.guide h2{font-size:1.4rem;margin:2.2em 0 .3em;padding-top:.6em;border-top:1px solid var(--g-line)}
.guide h3{font-size:1.1rem;margin:0 0 .2em}.guide h4{font-size:1.05rem;margin:1.6em 0 .2em}.guide p{margin:.4em 0}.guide .g-muted{color:var(--g-muted)}
.guide a{color:var(--g-accent)}.guide code,.guide pre{font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:.86em;background:var(--g-code);border-radius:6px;color:var(--g-fg)}
.guide code{padding:.1em .35em}.guide pre{padding:.6em .8em;white-space:pre-wrap;word-break:break-word;margin:.4em 0 0;max-height:28em;overflow:auto}
.guide pre code{padding:0;background:none}
.guide .g-toc{display:flex;flex-wrap:wrap;gap:8px;margin:16px 0}.guide .g-toc a{background:var(--g-chip);padding:4px 10px;border-radius:999px;text-decoration:none;font-size:.9rem}
.guide .g-step{background:var(--g-card);border:1px solid var(--g-line);border-radius:12px;padding:16px;margin:16px 0}
.guide .g-path{font-family:ui-monospace,monospace;font-size:.85rem;color:var(--g-muted);word-break:break-word}
.guide .g-grid{display:grid;grid-template-columns:1fr 1fr;gap:12px;margin:.6em 0}
.guide .g-grid>div>b:first-child{display:block;font-size:.78rem;text-transform:uppercase;letter-spacing:.04em;color:var(--g-muted)}
.guide figure{margin:12px 0 0}.guide figure img{display:block;max-width:100%;height:auto;border:1px solid var(--g-line);border-radius:8px}
.guide figure.g-narrow{max-width:390px}
.guide figcaption{font-size:.85rem;color:var(--g-muted);margin-top:4px}
.guide .g-src{display:inline-block;font-size:.72rem;font-weight:600;padding:1px 7px;border-radius:999px;margin-right:6px;border:1px solid currentColor}
.guide .g-src.g-live{color:var(--g-ok)}.guide .g-src.g-test{color:var(--g-warn)}
.guide .g-twin{margin-top:.6em;color:var(--g-muted)}
.guide .g-box{background:var(--g-card);border:1px solid var(--g-line);border-left:4px solid var(--g-accent);border-radius:12px;padding:12px 16px;margin:16px 0}
.guide .g-table{overflow-x:auto}.guide table{border-collapse:collapse;width:100%;font-size:.92rem;background:var(--g-card)}
.guide td,.guide th{border:1px solid var(--g-line);padding:6px 8px;text-align:left;vertical-align:top}
.guide ul{margin:.4em 0;padding-left:1.4em}
.guide .g-home{font-size:.9rem}
@media (max-width:700px){.guide .g-grid{grid-template-columns:1fr}.guide h1{font-size:1.5rem}}
'''


def sha(path):
    with open(path, 'rb') as f:
        return hashlib.sha256(f.read()).hexdigest()


def rel(path):
    return os.path.relpath(path, ROOT)


def webp_size(path):
    """Width and height of a WebP file (VP8, VP8L or VP8X)."""
    with open(path, 'rb') as f:
        b = f.read(40)
    if b[:4] != b'RIFF' or b[8:12] != b'WEBP':
        raise SystemExit(f'{rel(path)}: not a WebP file')
    kind = b[12:16]
    if kind == b'VP8X':
        return 1 + int.from_bytes(b[24:27], 'little'), 1 + int.from_bytes(b[27:30], 'little')
    if kind == b'VP8L':
        v = struct.unpack('<I', b[21:25])[0]
        return (v & 0x3FFF) + 1, ((v >> 14) & 0x3FFF) + 1
    if kind == b'VP8 ':
        w, h = struct.unpack('<HH', b[26:30])
        return w & 0x3FFF, h & 0x3FFF
    raise SystemExit(f'{rel(path)}: unknown WebP kind {kind!r}')


def inline(s):
    """Escape s and apply **bold**, `code` and [text](url)."""
    out, pos = [], 0
    for m in re.finditer(r'`([^`]+)`', s):
        out.append(_inline_text(s[pos:m.start()]))
        out.append('<code>' + html.escape(m.group(1)) + '</code>')
        pos = m.end()
    out.append(_inline_text(s[pos:]))
    return ''.join(out)


def _inline_text(s):
    s = html.escape(s, quote=False)
    s = re.sub(r'\*\*(.+?)\*\*', r'<b>\1</b>', s)

    def link(m):
        url = m.group(2)
        if not re.match(r'^(https?://|/|#|[A-Za-z0-9_.-]+(/|$|#))', url):
            raise SystemExit(f'refused link target {url!r}')
        return f'<a href="{html.escape(url)}">{m.group(1)}</a>'
    return re.sub(r'\[([^\]]+)\]\(([^)\s]+)\)', link, s)


def parse_front(text, name):
    if not text.startswith('---\n'):
        return None, text
    end = text.index('\n---\n', 4)
    meta = {}
    for line in text[4:end].splitlines():
        if line.strip():
            k, v = line.split(':', 1)
            meta[k.strip()] = v.strip()
    for k in ('title', 'out', 'shots', 'img_url'):
        if k not in meta:
            raise SystemExit(f'{name}: front matter needs {k}')
    return meta, text[end + 5:]


class Guide:
    def __init__(self, md_path):
        self.md = md_path
        with open(md_path) as f:
            self.meta, self.body = parse_front(f.read(), rel(md_path))
        if self.meta is None:
            return
        m = self.meta
        self.out = os.path.join(ROOT, m['out'])
        self.shots = os.path.join(ROOT, m['shots'])
        self.img_url = m['img_url'] if m['img_url'].endswith('/') else m['img_url'] + '/'
        self.twin = m.get('twin', 'Same from a shell')
        self.sources = [os.path.join(ROOT, s.strip()) for s in m.get('sources', '').split(',') if s.strip()]
        self.used = []

    # --- rendering -------------------------------------------------------
    def figure(self, line):
        m = re.match(r'^!\[([^\]]*)\]\(([^)\s]+)(?:\s+"([^"]*)")?\)(\{\.narrow\})?\s*$', line)
        if not m:
            raise SystemExit(f'{rel(self.md)}: bad image line: {line}')
        cap, fn, src, narrow = m.groups()
        p = os.path.join(self.shots, fn)
        if not fn.endswith('.webp') or '/' in fn or not os.path.exists(p):
            raise SystemExit(f'{rel(self.md)}: shot {fn} must be a .webp file in {rel(self.shots)}')
        if fn not in self.used:
            self.used.append(fn)
        w, h = webp_size(p)
        chip = ''
        if src:
            cls = 'g-test' if src == 'test data' else 'g-live'
            chip = f'<span class="g-src {cls}">{html.escape(src)}</span>'
        figcap = f'<figcaption>{chip}{inline(cap)}</figcaption>' if (cap or chip) else ''
        klass = ' class="g-narrow"' if narrow else ''
        return (f'<figure{klass}><img loading="lazy" width="{w}" height="{h}" src="{html.escape(self.img_url + fn)}" '
                f'alt="{html.escape(cap)}">{figcap}</figure>')

    def render(self):
        lines = self.body.splitlines()
        out, toc = [], []
        chap_no, step_no, in_step = '', 0, False
        fields = {}
        i = 0

        def close_step():
            nonlocal in_step
            if in_step:
                out.append('</section>')
                in_step = False

        def flush_fields():
            if 'Page' in fields:
                out.append(f'<div class="g-path">{inline(fields.pop("Page"))}</div>')
            if 'What' in fields or 'Why' in fields:
                out.append('<div class="g-grid"><div><b>What</b>' + inline(fields.pop('What', '')) +
                           '</div><div><b>Why</b>' + inline(fields.pop('Why', '')) + '</div></div>')

        para = []

        def flush_para():
            if para:
                flush_fields()
                out.append('<p>' + inline(' '.join(para)) + '</p>')
                para.clear()

        while i < len(lines):
            line = lines[i]
            st = line.strip()
            if not st:
                flush_para()
                i += 1
                continue
            if st.startswith('## '):
                flush_para(); flush_fields(); close_step()
                m = re.match(r'^## (.+?)(?:\s+\{#([a-z0-9-]+)\})?$', st)
                title, cid = m.group(1), m.group(2) or re.sub(r'[^a-z0-9]+', '-', m.group(1).lower()).strip('-')
                nm = re.match(r'^(\d+)\.\s', title)
                chap_no, step_no = (nm.group(1) if nm else ''), 0
                toc.append((cid, title))
                out.append(f'<h2 id="{cid}">{inline(title)}</h2>')
            elif st.startswith('### '):
                flush_para(); flush_fields(); close_step()
                step_no += 1
                num = f'{chap_no}.{step_no} ' if chap_no else ''
                out.append(f'<section class="g-step"><h3>{html.escape(num)}{inline(st[4:])}</h3>')
                in_step = True
            elif st.startswith('#### '):
                flush_para(); flush_fields(); close_step()
                out.append(f'<h4>{inline(st[5:])}</h4>')
            elif re.match(r'^(Page|What|Why): ', st) and in_step:
                flush_para()
                k, v = st.split(': ', 1)
                fields[k] = v
            elif st.startswith('!['):
                flush_para(); flush_fields()
                out.append(self.figure(st))
            elif st.startswith('```'):
                flush_para(); flush_fields()
                info = st[3:].strip()
                j = i + 1
                block = []
                while j < len(lines) and lines[j].strip() != '```':
                    block.append(lines[j])
                    j += 1
                if j == len(lines):
                    raise SystemExit(f'{rel(self.md)}: unclosed ``` at line {i + 1}')
                if info == 'twin':
                    out.append(f'<p class="g-twin">{html.escape(self.twin)}</p>')
                out.append('<pre>' + html.escape('\n'.join(block)) + '</pre>')
                i = j
            elif st.startswith('>'):
                flush_para(); flush_fields()
                j = i
                box = []
                while j < len(lines) and lines[j].strip().startswith('>'):
                    box.append(lines[j].strip()[1:].strip())
                    j += 1
                parts, buf = [], []
                for b in box + ['']:
                    if b.startswith('### '):
                        parts.append(f'<h3>{inline(b[4:])}</h3>')
                    elif b:
                        buf.append(b)
                        continue
                    if buf:
                        parts.append('<p>' + inline(' '.join(buf)) + '</p>')
                        buf = []
                out.append('<div class="g-box">' + ''.join(parts) + '</div>')
                i = j - 1
            elif st.startswith('- '):
                flush_para(); flush_fields()
                items = []
                j = i
                while j < len(lines) and lines[j].strip().startswith('- '):
                    items.append(lines[j].strip()[2:])
                    j += 1
                out.append('<ul>' + ''.join(f'<li>{inline(t)}</li>' for t in items) + '</ul>')
                i = j - 1
            elif st.startswith('|'):
                flush_para(); flush_fields()
                rows = []
                j = i
                while j < len(lines) and lines[j].strip().startswith('|'):
                    cells = [c.strip() for c in lines[j].strip().strip('|').split('|')]
                    if not all(re.match(r'^:?-+:?$', c) for c in cells):
                        rows.append(cells)
                    j += 1
                head, rest = rows[0], rows[1:]
                out.append('<div class="g-table"><table><thead><tr>' + ''.join(f'<th>{inline(c)}</th>' for c in head) +
                           '</tr></thead><tbody>' + ''.join('<tr>' + ''.join(f'<td>{inline(c)}</td>' for c in r) + '</tr>' for r in rest) +
                           '</tbody></table></div>')
                i = j - 1
            else:
                para.append(st)
            i += 1
        flush_para(); flush_fields(); close_step()

        head = []
        if self.meta.get('home'):
            url, text = self.meta['home'].split('|', 1)
            head.append(f'<p class="g-home"><a href="{html.escape(url)}">{html.escape(text)}</a></p>')
        if self.meta.get('kicker'):
            head.append(f'<p class="g-muted">{inline(self.meta["kicker"])}</p>')
        head.append(f'<h1>{inline(self.meta["title"])}</h1>')
        # The intro (before the first ##) comes before the table of contents.
        first_h2 = next((k for k, s in enumerate(out) if s.startswith('<h2 ')), len(out))
        toc_html = '<nav class="g-toc" aria-label="Chapters">' + ''.join(
            f'<a href="#{cid}">{inline(t)}</a>' for cid, t in toc) + '</nav>' if toc else ''
        body = ''.join(head + out[:first_h2] + [toc_html] + out[first_h2:])
        return '<div class="guide">' + body + '</div>\n'

    def outputs(self):
        body = self.render()
        page = ('<!doctype html>\n<html lang="en"><head><meta charset="utf-8">'
                '<meta name="viewport" content="width=device-width, initial-scale=1">'
                '<meta name="color-scheme" content="light dark">'
                f'<title>{html.escape(self.meta["title"])}</title>'
                '<link rel="stylesheet" href="guide.css"></head>\n'
                f'<body class="guide-page">{body}</body></html>\n')
        extra = sorted(set(os.listdir(self.shots)) - set(self.used))
        if extra:
            raise SystemExit(f'{rel(self.shots)}: not used by {rel(self.md)}: {", ".join(extra)}')
        return {'index.html': page, 'body.html': body, 'guide.css': CSS}

    def stamp(self, outs):
        srcs = [os.path.join(HERE, 'build.py'), self.md] + self.sources + [os.path.join(self.shots, f) for f in sorted(self.used)]
        lines = ['# generated by guide-site/build.py; a test re-hashes every file listed here']
        for p in srcs:
            if not os.path.exists(p):
                raise SystemExit(f'{rel(self.md)}: source {rel(p)} is missing')
            lines.append(f'src {sha(p)}  {rel(p)}')
        for name, data in sorted(outs.items()):
            lines.append(f'out {hashlib.sha256(data.encode()).hexdigest()}  {rel(os.path.join(self.out, name))}')
        return '\n'.join(lines) + '\n'


def guides():
    for fn in sorted(os.listdir(HERE)):
        if fn.endswith('.md'):
            g = Guide(os.path.join(HERE, fn))
            if g.meta is not None:
                yield g


def main():
    check = '--check' in sys.argv[1:]
    stale = []
    for g in guides():
        outs = g.outputs()
        outs_all = dict(outs, **{'guide.stamp': g.stamp(outs)})
        for name, data in outs_all.items():
            p = os.path.join(g.out, name)
            if check:
                cur = open(p).read() if os.path.exists(p) else None
                if cur != data:
                    stale.append(rel(p))
            else:
                os.makedirs(g.out, exist_ok=True)
                with open(p, 'w') as f:
                    f.write(data)
        if not check:
            size = sum(os.path.getsize(os.path.join(g.shots, f)) for f in g.used) + len(outs['index.html'])
            print(f'{rel(g.out)}: {len(g.used)} shots, {size / 1e6:.2f} MB')
    if stale:
        print('stale guide output (run python3 guide-site/build.py):\n  ' + '\n  '.join(stale))
        sys.exit(1)


if __name__ == '__main__':
    main()
