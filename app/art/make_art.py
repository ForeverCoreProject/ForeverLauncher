"""Draws the launcher's artwork as SVG into app/ui/art/: three backdrops, the launcher's logo, the game-logo
emblem and the patch notes vignette; and the app's icon (app_icon).

All of it is original, drawn from shapes here (the repository carries no game artwork). Seeded, so a run without
changes writes the same files. Run: python3 app/art/make_art.py
"""
import math
import random
import sys
from pathlib import Path

OUT = Path(__file__).resolve().parents[1] / "ui" / "art"
W, H = 1600, 1000


def ridge(rng, y, amp, step, rough, w=W, h=H, base=None):
    """A mountain/hill silhouette path from left to right at height y."""
    pts, x = [], -40
    v = y
    while x <= w + 40:
        v += rng.uniform(-rough, rough)
        v = max(y - amp, min(y + amp, v))
        pts.append((x, v))
        x += rng.uniform(step * 0.6, step * 1.4)
    d = f"M{-40},{base or h} " + " ".join(f"L{px:.0f},{py:.0f}" for px, py in pts) + f" L{w + 40},{base or h} Z"
    return d


def peaks(rng, y, n, hmin, hmax, w=W, h=H, snow=None):
    """Jagged peaks; returns (body path, snow-cap path)."""
    xs = sorted(rng.uniform(-100, w + 100) for _ in range(n))
    # each peak is its own closed subpath so overlapping flanks never cancel out (nonzero winding)
    body, caps = [f"M-100,{h} L-100,{y} L{w + 100},{y} L{w + 100},{h} Z"], []
    for x in xs:
        top = y - rng.uniform(hmin, hmax)
        half = rng.uniform(110, 230)
        body.append(f"M{x - half:.0f},{y + 2:.0f} L{x - half * 0.35:.0f},{(top + y) / 2 + rng.uniform(-20, 20):.0f} "
                    f"L{x:.0f},{top:.0f} L{x + half * 0.4:.0f},{(top + y) / 2 + rng.uniform(-20, 20):.0f} L{x + half:.0f},{y + 2:.0f} Z")
        if snow:
            s = (y - top) * 0.28
            caps.append(f"M{x - half * 0.2:.0f},{top + s:.0f} L{x:.0f},{top:.0f} L{x + half * 0.2:.0f},{top + s:.0f} "
                        f"L{x + half * 0.06:.0f},{top + s * 0.75:.0f} L{x - half * 0.05:.0f},{top + s * 1.1:.0f} Z")
    return " ".join(body), " ".join(caps)


def pines(rng, y, n, hmin, hmax, w=W, jitter=30, avoid=()):
    """A row of pines; `avoid` lists (x0, x1) spans left clear."""
    out = []
    for _ in range(n):
        x = rng.uniform(-20, w + 20)
        if any(a <= x <= b for a, b in avoid):
            continue
        hh = rng.uniform(hmin, hmax)
        base = y + rng.uniform(-jitter, jitter)
        wd = hh * 0.32
        tiers = 4
        d = f"M{x - 2:.0f},{base:.0f} L{x - 2:.0f},{base - hh * 0.12:.0f} "
        pts = []
        for i in range(tiers):
            ty = base - hh * 0.12 - i * hh * 0.22
            tw = wd * (1 - i / (tiers + 0.5))
            pts.append((ty, tw))
        left = " ".join(f"L{x - tw:.0f},{ty:.0f} L{x - tw * 0.45:.0f},{ty - hh * 0.16:.0f}" for ty, tw in pts)
        right = " ".join(f"L{x + tw * 0.45:.0f},{ty - hh * 0.16:.0f} L{x + tw:.0f},{ty:.0f}" for ty, tw in reversed(pts))
        d += left + f" L{x:.0f},{base - hh:.0f} " + right + f" L{x + 2:.0f},{base - hh * 0.12:.0f} L{x + 2:.0f},{base:.0f} Z"
        out.append(d)
    return " ".join(out)


def stars(rng, n, ymax, w=W):
    return "".join(
        f'<circle cx="{rng.uniform(0, w):.0f}" cy="{rng.uniform(0, ymax):.0f}" r="{rng.choice([0.7, 0.9, 1.1, 1.4, 1.8]):.1f}" '
        f'opacity="{rng.uniform(0.35, 1):.2f}"/>' for _ in range(n))


def svg(body, w=W, h=H):
    return (f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {w} {h}" preserveAspectRatio="xMidYMid slice">'
            f"{body}</svg>\n")


# ---------------------------------------------------------------------------------------------- high-fantasy scenes
# Warm, painterly high-fantasy in the spirit of classic MMO key art: chunky stylised trees, stone keeps with tall
# slate-blue roofs and gold finials, arcane gates. Generic genre motifs only: no real game's places, crests or logos.

def oak(rng, x, y, r, greens=("#1f3d1c", "#2f5a26", "#4c7d33", "#7fae45")):
    """A stylised round-canopied tree: a trunk, then clusters of circles from shadow to sunlit highlight."""
    out = [f'<path d="M{x - r * .12:.0f},{y:.0f} L{x - r * .06:.0f},{y - r * 1.1:.0f} L{x + r * .08:.0f},{y - r * 1.1:.0f} L{x + r * .14:.0f},{y:.0f} Z" fill="#3b2616"/>']
    cy = y - r * 1.35
    for layer, color in enumerate(greens):
        n = 7 - layer
        for _ in range(n):
            a = rng.uniform(0, 2 * math.pi)
            d = rng.uniform(0, r * (0.62 - layer * 0.1))
            cr = r * rng.uniform(0.42, 0.62) * (1 - layer * 0.14)
            # highlights drift up and to the left, toward the light
            ox, oy = -layer * r * 0.09, -layer * r * 0.11
            out.append(f'<circle cx="{x + math.cos(a) * d + ox:.0f}" cy="{cy + math.sin(a) * d * 0.75 + oy:.0f}" r="{cr:.0f}" fill="{color}"/>')
    return "".join(out)


def tower(x, base, w, h, roof, roof_color="#2c5aa0", roof_light="#4f86d6", stone="#cdbb98", shade="#9c8a6a", banner=None):
    """A round-looking stone tower with a tall conical roof, a gold finial and an optional pennant."""
    top = base - h
    out = [
        f'<rect x="{x:.0f}" y="{top:.0f}" width="{w:.0f}" height="{h:.0f}" fill="{stone}"/>',
        f'<rect x="{x + w * .62:.0f}" y="{top:.0f}" width="{w * .38:.0f}" height="{h:.0f}" fill="{shade}"/>',
        f'<rect x="{x - w * .08:.0f}" y="{top - 6:.0f}" width="{w * 1.16:.0f}" height="10" fill="{shade}"/>',
        f'<path d="M{x - w * .14:.0f},{top - 2:.0f} L{x + w / 2:.0f},{top - roof:.0f} L{x + w * 1.14:.0f},{top - 2:.0f} Z" fill="{roof_color}"/>',
        f'<path d="M{x - w * .14:.0f},{top - 2:.0f} L{x + w / 2:.0f},{top - roof:.0f} L{x + w * .42:.0f},{top - 2:.0f} Z" fill="{roof_light}"/>',
        f'<circle cx="{x + w / 2:.0f}" cy="{top - roof - 4:.0f}" r="4" fill="#f4cd6a"/>',
        f'<rect x="{x + w * .38:.0f}" y="{top + h * .25:.0f}" width="{max(4, w * .2):.0f}" height="{max(8, w * .34):.0f}" rx="3" fill="#2a1d12"/>',
        f'<rect x="{x + w * .38:.0f}" y="{top + h * .25:.0f}" width="{max(4, w * .2):.0f}" height="{max(8, w * .34):.0f}" rx="3" fill="#ffcf6b" opacity=".75"/>',
    ]
    if banner:
        fx, fy = x + w / 2, top - roof - 4
        out.append(f'<path d="M{fx:.0f},{fy:.0f} V{fy - 26:.0f}" stroke="#5a4320" stroke-width="2"/>'
                   f'<path d="M{fx:.0f},{fy - 26:.0f} L{fx + 30:.0f},{fy - 20:.0f} L{fx + 22:.0f},{fy - 15:.0f} L{fx + 30:.0f},{fy - 10:.0f} L{fx:.0f},{fy - 12:.0f} Z" fill="{banner}"/>')
    return "".join(out)


def wall(x0, x1, top, base, stone="#c2ae88", shade="#8f7d5e"):
    out = [f'<rect x="{x0:.0f}" y="{top:.0f}" width="{x1 - x0:.0f}" height="{base - top:.0f}" fill="{stone}"/>',
           f'<rect x="{x0:.0f}" y="{top + (base - top) * .55:.0f}" width="{x1 - x0:.0f}" height="{(base - top) * .45:.0f}" fill="{shade}" opacity=".55"/>']
    x = x0
    while x < x1 - 8:
        out.append(f'<rect x="{x:.0f}" y="{top - 10:.0f}" width="10" height="11" fill="{stone}"/>')
        x += 18
    return "".join(out)


def rays(cx, cy, n, color, length=1400, spread=0.09, seed=3):
    rng = random.Random(seed)
    out = []
    for _ in range(n):
        a = rng.uniform(math.pi * 0.95, math.pi * 2.05)
        w = rng.uniform(spread * 0.4, spread)
        x1, y1 = cx + math.cos(a - w) * length, cy + math.sin(a - w) * length
        x2, y2 = cx + math.cos(a + w) * length, cy + math.sin(a + w) * length
        out.append(f'<path d="M{cx},{cy} L{x1:.0f},{y1:.0f} L{x2:.0f},{y2:.0f} Z" fill="{color}" opacity="{rng.uniform(.05, .14):.2f}"/>')
    return "".join(out)


def scene_kingdom():
    """A walled hill city at golden hour above a lake, oaks in the foreground."""
    rng = random.Random(101)
    p1, c1 = peaks(rng, 600, 12, 140, 300, snow=True)
    body = f"""
<defs>{PAINT_DEFS}
 <linearGradient id="sky" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#22427e"/><stop offset=".42" stop-color="#7d7fb4"/><stop offset=".68" stop-color="#f0a96a"/><stop offset="1" stop-color="#ffe0a0"/></linearGradient>
 <radialGradient id="sun" cx=".5" cy=".5" r=".5"><stop offset="0" stop-color="#fff6d8"/><stop offset=".25" stop-color="#ffe39a" stop-opacity=".9"/><stop offset="1" stop-color="#ffb35a" stop-opacity="0"/></radialGradient>
 <linearGradient id="haze" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#ffd59a" stop-opacity="0"/><stop offset="1" stop-color="#ffd59a" stop-opacity=".45"/></linearGradient>
 <linearGradient id="lake" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#f2c88a"/><stop offset=".3" stop-color="#6f9cc4"/><stop offset="1" stop-color="#21466e"/></linearGradient>
 <linearGradient id="grass" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#5f8f3a"/><stop offset="1" stop-color="#1f3a18"/></linearGradient>
</defs>
<rect width="{W}" height="{H}" fill="url(#sky)"/>
<g fill="#fff" opacity=".6">{stars(rng, 60, 220)}</g>
{rays(1060, 560, 16, "#fff1c4")}
<circle cx="1060" cy="560" r="380" fill="url(#sun)"/>
"""
    for _ in range(8):
        y, x = rng.uniform(260, 470), rng.uniform(-200, 1500)
        body += (f'<ellipse cx="{x:.0f}" cy="{y:.0f}" rx="{rng.uniform(140, 320):.0f}" ry="{rng.uniform(14, 30):.0f}" '
                 f'fill="#ffe7c2" opacity="{rng.uniform(.18, .4):.2f}"/>')
    body += f'<path d="{p1}" fill="#7470a8"/><path d="{c1}" fill="#fbe9d0" opacity=".85"/>'
    body += f'<rect y="500" width="{W}" height="160" fill="url(#haze)"/>'
    body += f'<path d="{ridge(rng, 650, 30, 90, 18)}" fill="#5d7f7a"/>'
    # lake
    body += f'<rect y="660" width="{W}" height="340" fill="url(#lake)"/>'
    body += '<g stroke="#fff3d0" stroke-opacity=".35" stroke-width="2">' + "".join(
        f'<line x1="{x:.0f}" x2="{x + rng.uniform(40, 160):.0f}" y1="{y:.0f}" y2="{y:.0f}"/>'
        for x, y in [(rng.uniform(0, W), rng.uniform(680, 860)) for _ in range(26)]) + "</g>"
    # the hill and its city
    body += '<path d="M760,700 C860,560 1020,520 1160,520 C1300,520 1420,580 1540,700 Z" fill="#4f7d34"/>'
    body += '<path d="M760,700 C860,600 980,570 1080,570 C1000,600 900,650 880,700 Z" fill="#6e9b44" opacity=".7"/>'
    city = wall(870, 1440, 560, 640)
    for x, w, h, roof, banner in [(880, 46, 150, 90, "#b3261e"), (960, 38, 120, 70, None), (1030, 60, 220, 140, "#2c5aa0"),
                                  (1110, 34, 110, 64, None), (1160, 54, 260, 170, "#b3261e"), (1240, 40, 140, 80, None),
                                  (1300, 50, 190, 120, "#2c5aa0"), (1380, 44, 130, 80, "#b3261e")]:
        city += tower(x, 600, w, h, roof, banner=banner)
    # the great hall's gable roof in front
    city += ('<path d="M1060,600 L1060,520 L1140,470 L1220,520 L1220,600 Z" fill="#d8c7a2"/>'
             '<path d="M1048,524 L1140,450 L1232,524 Z" fill="#2c5aa0"/><path d="M1048,524 L1140,450 L1140,524 Z" fill="#4f86d6"/>'
             '<circle cx="1140" cy="540" r="16" fill="#2a1d12"/><circle cx="1140" cy="540" r="13" fill="#ffcf6b" opacity=".8"/>')
    city += wall(900, 1420, 620, 700, stone="#b8a27a", shade="#7f6c4c")
    city += '<path d="M1120,700 L1120,660 Q1140,640 1160,660 L1160,700 Z" fill="#3a2a18"/>'
    body += city
    # the city in the lake
    body += (f'<g opacity=".22" transform="translate(0,1400) scale(1,-1)"><clipPath id="rc"><rect y="700" width="{W}" height="300"/></clipPath>'
             f'<g clip-path="url(#rc)">{wall(870, 1440, 560, 700)}</g></g>')
    # birds
    for _ in range(7):
        x, y, s = rng.uniform(500, 1000), rng.uniform(300, 440), rng.uniform(.7, 1.3)
        body += (f'<path d="M{x:.0f},{y:.0f} q{8 * s:.1f},{-7 * s:.1f} {16 * s:.1f},0 q{8 * s:.1f},{-7 * s:.1f} {16 * s:.1f},0" '
                 f'fill="none" stroke="#3a2a3a" stroke-width="{2.2 * s:.1f}" stroke-linecap="round"/>')
    # foreground: grassy banks, a road and oaks framing the view
    body += '<path d="M-40,1000 L-40,760 C160,720 380,740 560,800 C700,850 760,930 820,1000 Z" fill="url(#grass)"/>'
    body += '<path d="M1600,1000 L1600,780 C1480,760 1380,790 1300,840 C1240,880 1220,950 1200,1000 Z" fill="url(#grass)"/>'
    body += '<path d="M360,1000 C420,900 520,840 640,800 C560,850 500,920 470,1000 Z" fill="#b59a6a" opacity=".8"/>'
    for x, y, r in [(80, 900, 150), (250, 860, 110), (-20, 820, 120), (1480, 900, 150), (1340, 910, 100), (1580, 820, 120)]:
        body += oak(rng, x, y, r)
    body += '<g fill="#ffe7a0">' + "".join(
        f'<circle cx="{rng.uniform(0, W):.0f}" cy="{rng.uniform(500, 950):.0f}" r="{rng.uniform(1, 2.6):.1f}" opacity="{rng.uniform(.3, .8):.2f}"/>'
        for _ in range(40)) + "</g>"
    return svg(finish(body))


def scene_runegate():
    """A ruined stone gate at dusk, its arch filled with swirling arcane light, braziers burning either side."""
    rng = random.Random(202)
    cx, cy = 980, 560
    body = f"""
<defs>{PAINT_DEFS}
 <linearGradient id="sky" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#0e0820"/><stop offset=".5" stop-color="#3a1d5c"/><stop offset="1" stop-color="#7a3f6a"/></linearGradient>
 <radialGradient id="portal" cx=".5" cy=".5" r=".5"><stop offset="0" stop-color="#e6fff0"/><stop offset=".25" stop-color="#7dffb0"/><stop offset=".6" stop-color="#7a3cff"/><stop offset="1" stop-color="#2a0a5a"/></radialGradient>
 <radialGradient id="spill" cx=".5" cy=".5" r=".5"><stop offset="0" stop-color="#8affc0" stop-opacity=".55"/><stop offset="1" stop-color="#8affc0" stop-opacity="0"/></radialGradient>
 <radialGradient id="fire" cx=".5" cy=".7" r=".6"><stop offset="0" stop-color="#fff2b0"/><stop offset=".4" stop-color="#ff9a2a"/><stop offset="1" stop-color="#c2280a" stop-opacity="0"/></radialGradient>
 <linearGradient id="stone" x1="0" y1="0" x2="1" y2="0"><stop offset="0" stop-color="#6d6270"/><stop offset=".6" stop-color="#4b4152"/><stop offset="1" stop-color="#2e2634"/></linearGradient>
 <filter id="blur" x="-30%" y="-30%" width="160%" height="160%"><feGaussianBlur stdDeviation="10"/></filter>
</defs>
<rect width="{W}" height="{H}" fill="url(#sky)"/>
<g fill="#fff">{stars(rng, 200, 520)}</g>
<circle cx="300" cy="200" r="60" fill="#f2e7ff" opacity=".85"/><circle cx="322" cy="188" r="56" fill="#1a0e30" opacity=".9"/>
<path d="{ridge(rng, 640, 60, 110, 40)}" fill="#2c1840"/>
"""
    # floating rocks
    for x, y, r in [(520, 300, 40), (1340, 250, 55), (1460, 420, 28), (640, 180, 22), (1200, 140, 18)]:
        body += (f'<path d="M{x - r},{y} L{x - r * .6:.0f},{y - r * .5:.0f} L{x + r * .5:.0f},{y - r * .6:.0f} L{x + r},{y} '
                 f'L{x + r * .2:.0f},{y + r * 1.3:.0f} Z" fill="#3a2a48"/><path d="M{x - r},{y} L{x - r * .6:.0f},{y - r * .5:.0f} '
                 f'L{x + r * .5:.0f},{y - r * .6:.0f} L{x + r},{y} Z" fill="#7d6a8a"/>')
    # the light the gate throws
    body += f'<ellipse cx="{cx}" cy="{cy + 40}" rx="520" ry="380" fill="url(#spill)"/>'
    # gate: two pillars of blocks and a round arch
    for px in (cx - 260, cx + 170):
        for i in range(8):
            by = 760 - (i + 1) * 62
            bw = 90 + rng.uniform(-6, 6)
            body += f'<rect x="{px + rng.uniform(-4, 4):.0f}" y="{by:.0f}" width="{bw:.0f}" height="58" rx="4" fill="url(#stone)" stroke="#1d1622" stroke-width="3"/>'
        # glowing runes
        for i in range(4):
            gy = 720 - i * 110
            body += (f'<path d="M{px + 35},{gy} l10,-22 l10,22 m-16,-8 h12" fill="none" stroke="#7dffd0" stroke-width="3" '
                     f'stroke-linecap="round" opacity=".9"/>')
    arch = []
    for i in range(11):
        a0 = math.pi + i * math.pi / 11
        a1 = math.pi + (i + 1) * math.pi / 11
        ro, ri = 300, 220
        p = [(cx + ro * math.cos(a0), 268 + ro * math.sin(a0) + 30), (cx + ro * math.cos(a1), 268 + ro * math.sin(a1) + 30),
             (cx + ri * math.cos(a1), 268 + ri * math.sin(a1) + 30), (cx + ri * math.cos(a0), 268 + ri * math.sin(a0) + 30)]
        arch.append("M" + " L".join(f"{x:.0f},{y + 200:.0f}" for x, y in p) + " Z")
    body += f'<path d="{" ".join(arch)}" fill="url(#stone)" stroke="#1d1622" stroke-width="3"/>'
    body += f'<path d="M{cx - 140},{cy - 120} L{cx - 120},{cy - 160} L{cx + 120},{cy - 160} L{cx + 140},{cy - 120} Z" fill="#7dffd0" opacity="0"/>'
    # the swirl
    body += f'<ellipse cx="{cx - 45}" cy="{cy + 20}" rx="170" ry="210" fill="url(#portal)" filter="url(#blur)"/>'
    body += f'<ellipse cx="{cx - 45}" cy="{cy + 20}" rx="160" ry="200" fill="url(#portal)" opacity=".85"/>'
    sw = []
    for k in range(5):
        pts = []
        for t in range(60):
            a = t * 0.22 + k * 1.25
            r = 6 + t * 2.6
            pts.append((cx - 45 + math.cos(a) * r * 0.82, cy + 20 + math.sin(a) * r))
        sw.append("M" + " L".join(f"{x:.0f},{y:.0f}" for x, y in pts))
    body += f'<path d="{" ".join(sw)}" fill="none" stroke="#e8fff4" stroke-width="3" opacity=".45" stroke-linecap="round"/>'
    # ground, braziers
    body += '<path d="M-40,1000 L-40,760 C300,730 700,770 980,770 C1260,770 1400,740 1640,760 L1640,1000 Z" fill="#2a1a24"/>'
    body += '<g stroke="#120a10" stroke-width="3" fill="none" opacity=".7"><path d="M700,820 l60,30 l-20,40 l70,30"/><path d="M1200,830 l-50,40 l30,30"/><path d="M300,880 l80,10 l40,50"/></g>'
    for bx in (cx - 420, cx + 330):
        body += (f'<circle cx="{bx + 30}" cy="700" r="110" fill="url(#fire)" opacity=".45"/>'
                 f'<path d="M{bx},{760} L{bx + 10},{700} L{bx + 50},{700} L{bx + 60},{760} Z" fill="#3a2a30"/>'
                 f'<rect x="{bx - 6}" y="690" width="72" height="14" rx="4" fill="#5a4048"/>'
                 f'<path d="M{bx + 6},690 C{bx + 6},650 {bx + 26},640 {bx + 30},600 C{bx + 40},640 {bx + 56},650 {bx + 54},690 Z" fill="url(#fire)"/>')
    body += '<g fill="#9affc8">' + "".join(
        f'<circle cx="{rng.uniform(600, 1300):.0f}" cy="{rng.uniform(300, 900):.0f}" r="{rng.uniform(1, 3):.1f}" opacity="{rng.uniform(.3, .9):.2f}"/>'
        for _ in range(60)) + "</g>"
    return svg(finish(body))


# ---------------------------------------------------------------------------------------------- painterly finish
# WoW's key art is painted: soft edges, atmospheric depth, film grain, light pooling in the middle. These helpers give
# the flat shapes some of that: a displacement filter that roughens edges like brush strokes, grain, a vignette.

PAINT_DEFS = """
 <filter id="brush" x="-5%" y="-5%" width="110%" height="110%">
  <feTurbulence type="fractalNoise" baseFrequency="0.035" numOctaves="3" seed="7" result="n"/>
  <feDisplacementMap in="SourceGraphic" in2="n" scale="14" xChannelSelector="R" yChannelSelector="G"/>
 </filter>
 <filter id="far" x="-5%" y="-5%" width="110%" height="110%">
  <feTurbulence type="fractalNoise" baseFrequency="0.02" numOctaves="2" seed="3" result="n"/>
  <feDisplacementMap in="SourceGraphic" in2="n" scale="10" xChannelSelector="R" yChannelSelector="G" result="d"/>
  <feGaussianBlur in="d" stdDeviation="1.6"/>
 </filter>
 <filter id="mist" x="-20%" y="-50%" width="140%" height="200%"><feGaussianBlur stdDeviation="28"/></filter>
 <filter id="grain" x="0" y="0" width="100%" height="100%">
  <feTurbulence type="fractalNoise" baseFrequency="0.85" numOctaves="2" seed="11" stitchTiles="stitch"/>
  <feColorMatrix values="0 0 0 0 .5  0 0 0 0 .5  0 0 0 0 .5  0 0 0 .09 0"/>
 </filter>
 <radialGradient id="vig" cx=".5" cy=".45" r=".75"><stop offset=".55" stop-color="#000" stop-opacity="0"/><stop offset="1" stop-color="#000" stop-opacity=".55"/></radialGradient>
"""


def finish(body):
    """Grain and a vignette over a scene."""
    return body + f'<rect width="{W}" height="{H}" filter="url(#grain)"/><rect width="{W}" height="{H}" fill="url(#vig)"/>'


def shaded_peaks(rng, y, n, hmin, hmax, lit, shadow, snow_lit, snow_shadow, light_from_left=True):
    """Peaks with a lit face and a shadowed face, snow on both: the painted-mountain look."""
    out = [f'<rect x="-100" y="{y}" width="{W + 200}" height="{H - y}" fill="{shadow}"/>']
    xs = sorted(rng.uniform(-150, W + 150) for _ in range(n))
    for x in xs:
        top = y - rng.uniform(hmin, hmax)
        half = rng.uniform(150, 280)
        lx, rx = x - half, x + half * rng.uniform(.8, 1.2)
        mid_l = (x - half * .45, (top + y) / 2 + rng.uniform(-25, 25))
        mid_r = (x + half * .5, (top + y) / 2 + rng.uniform(-25, 25))
        ridge_x = x + rng.uniform(-18, 18)
        out.append(f'<path d="M{lx:.0f},{y + 2} L{mid_l[0]:.0f},{mid_l[1]:.0f} L{x:.0f},{top:.0f} L{ridge_x:.0f},{y + 2} Z" fill="{lit if light_from_left else shadow}"/>')
        out.append(f'<path d="M{x:.0f},{top:.0f} L{mid_r[0]:.0f},{mid_r[1]:.0f} L{rx:.0f},{y + 2} L{ridge_x:.0f},{y + 2} Z" fill="{shadow if light_from_left else lit}"/>')
        # snow caps: one polygon per face, down the outer slope, then a wavy snow line back to the ridge
        d = (y - top) * rng.uniform(.3, .42)
        sl = (x - (x - mid_l[0]) * d / (mid_l[1] - top + 1e-6), top + d)
        sr = (x + (mid_r[0] - x) * d / (mid_r[1] - top + 1e-6), top + d * 1.05)
        wav_l = " ".join(f"L{sl[0] + (ridge_x - sl[0]) * t:.0f},{top + d * (1 + .18 * math.sin(t * 9 + x))  :.0f}" for t in (.2, .4, .6, .8))
        wav_r = " ".join(f"L{sr[0] + (ridge_x - sr[0]) * t:.0f},{top + d * (1.05 + .16 * math.cos(t * 8 + x)):.0f}" for t in (.2, .4, .6, .8))
        out.append(f'<path d="M{x:.0f},{top:.0f} L{sl[0]:.0f},{sl[1]:.0f} {wav_l} L{ridge_x:.0f},{top + d * 1.15:.0f} Z" fill="{snow_lit if light_from_left else snow_shadow}"/>')
        out.append(f'<path d="M{x:.0f},{top:.0f} L{sr[0]:.0f},{sr[1]:.0f} {wav_r} L{ridge_x:.0f},{top + d * 1.15:.0f} Z" fill="{snow_shadow if light_from_left else snow_lit}"/>')
    return "".join(out)


def snowy_pines(rng, y, n, hmin, hmax, body, snow, avoid=(), jitter=30):
    """Pines with snow lying on each tier."""
    out_b, out_s = [], []
    for _ in range(n):
        x = rng.uniform(-30, W + 30)
        if any(a <= x <= b for a, b in avoid):
            continue
        hh = rng.uniform(hmin, hmax)
        base = y + rng.uniform(-jitter, jitter)
        wd = hh * 0.3
        tiers = 5
        pts_l, pts_r = [], []
        for i in range(tiers):
            ty = base - hh * 0.1 - i * hh * 0.18
            tw = wd * (1 - i / (tiers + 0.6))
            pts_l += [(x - tw, ty), (x - tw * .4, ty - hh * .13)]
            pts_r = [(x + tw * .4, ty - hh * .13), (x + tw, ty)] + pts_r
            # snow along the top of the tier, lit side bigger
            out_s.append(f'M{x - tw * .95:.0f},{ty - 1:.0f} Q{x - tw * .55:.0f},{ty - hh * .07:.0f} {x - tw * .2:.0f},{ty - hh * .12:.0f} '
                         f'L{x + tw * .15:.0f},{ty - hh * .1:.0f} Q{x - tw * .3:.0f},{ty - hh * .04:.0f} {x - tw * .95:.0f},{ty - 1:.0f} Z')
        d = (f"M{x - 3:.0f},{base:.0f} L{x - 3:.0f},{base - hh * .1:.0f} " + " ".join(f"L{px:.0f},{py:.0f}" for px, py in pts_l)
             + f" L{x:.0f},{base - hh:.0f} " + " ".join(f"L{px:.0f},{py:.0f}" for px, py in pts_r)
             + f" L{x + 3:.0f},{base - hh * .1:.0f} L{x + 3:.0f},{base:.0f} Z")
        out_b.append(d)
    return f'<path d="{" ".join(out_b)}" fill="{body}"/><path d="{" ".join(out_s)}" fill="{snow}"/>'


def mist(y, h, color, opacity, seed):
    rng = random.Random(seed)
    return '<g filter="url(#mist)">' + "".join(
        f'<ellipse cx="{rng.uniform(-100, W + 100):.0f}" cy="{y + rng.uniform(-h / 3, h / 3):.0f}" rx="{rng.uniform(220, 520):.0f}" '
        f'ry="{rng.uniform(h * .25, h * .5):.0f}" fill="{color}" opacity="{opacity * rng.uniform(.6, 1):.2f}"/>' for _ in range(9)) + "</g>"


def scene_winter():
    """A snowy mountain forest at dusk: violet sky, mist between the ridges, snow-laden pines, one warm lantern."""
    rng = random.Random(404)
    body = f"""
<defs>{PAINT_DEFS}
 <linearGradient id="sky" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#0d1430"/><stop offset=".45" stop-color="#2b2f63"/><stop offset=".72" stop-color="#5a4f8a"/><stop offset="1" stop-color="#8d7fb0"/></linearGradient>
 <radialGradient id="glow" cx=".5" cy=".5" r=".5"><stop offset="0" stop-color="#ffd9b0" stop-opacity=".55"/><stop offset=".4" stop-color="#c79ad8" stop-opacity=".25"/><stop offset="1" stop-color="#c79ad8" stop-opacity="0"/></radialGradient>
 <radialGradient id="lamp" cx=".5" cy=".5" r=".5"><stop offset="0" stop-color="#ffcf7a" stop-opacity=".9"/><stop offset=".3" stop-color="#ff9a3c" stop-opacity=".35"/><stop offset="1" stop-color="#ff9a3c" stop-opacity="0"/></radialGradient>
 <linearGradient id="snowfield" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#9aa6d0"/><stop offset=".5" stop-color="#5d6594"/><stop offset="1" stop-color="#262a4a"/></linearGradient>
</defs>
<rect width="{W}" height="{H}" fill="url(#sky)"/>
<g fill="#fff">{stars(rng, 160, 380)}</g>
<ellipse cx="980" cy="520" rx="760" ry="420" fill="url(#glow)"/>
"""
    # clouds catching the last light
    body += mist(300, 120, "#e8c6d8", .35, 1)
    body += f'<g filter="url(#far)">{shaded_peaks(rng, 600, 9, 200, 380, "#8a86b8", "#5d5a8e", "#f1e6f2", "#b3aed3")}</g>'
    body += mist(590, 110, "#cfc6e6", .55, 2)
    body += f'<g filter="url(#far)">{shaded_peaks(rng, 690, 12, 90, 220, "#5f6496", "#3d4170", "#d9dcf0", "#8f95c2")}</g>'
    body += mist(690, 90, "#b9bde0", .5, 3)
    body += f'<g filter="url(#brush)">{snowy_pines(rng, 770, 70, 70, 150, "#2a2f55", "#a9b2dc", avoid=((1120, 1300),))}</g>'
    body += mist(790, 80, "#9aa3d0", .45, 4)
    body += f'<path d="{ridge(rng, 850, 25, 70, 14)}" fill="url(#snowfield)"/>'
    # a lantern by a path into the trees
    body += ('<ellipse cx="1210" cy="820" rx="190" ry="140" fill="url(#lamp)"/>'
             '<path d="M1060,1000 C1120,930 1170,880 1210,850 C1200,880 1180,940 1170,1000 Z" fill="#c9cce8" opacity=".55"/>'
             '<rect x="1206" y="760" width="7" height="90" fill="#1a1628"/><rect x="1196" y="742" width="26" height="26" rx="4" fill="#1a1628"/>'
             '<rect x="1201" y="747" width="16" height="16" rx="2" fill="#ffd38a"/>')
    body += f'<g filter="url(#brush)">{snowy_pines(rng, 960, 26, 220, 420, "#161a36", "#7f88b8", avoid=((380, 1100),))}</g>'
    # falling snow
    body += '<g fill="#fff">' + "".join(
        f'<circle cx="{rng.uniform(0, W):.0f}" cy="{rng.uniform(0, H):.0f}" r="{rng.uniform(.8, 2.6):.1f}" opacity="{rng.uniform(.25, .75):.2f}"/>'
        for _ in range(140)) + "</g>"
    return svg(finish(body))


def emblem():
    """The game-logo badge above Play: a gold ring with runic studs around a twilight sky disc, FOREVER on a gold
    banner across it. Original to this launcher; text is drawn by the system serif font."""
    studs = "".join(
        f'<circle cx="{200 + 150 * math.cos(a):.1f}" cy="{150 + 150 * math.sin(a):.1f}" r="5" fill="#ffe6a0" stroke="#6b4512" stroke-width="1.5"/>'
        for a in [i * math.pi / 8 for i in range(16)])
    ticks = "".join(
        f'<path d="M{200 + 132 * math.cos(a):.1f},{150 + 132 * math.sin(a):.1f} L{200 + 142 * math.cos(a):.1f},{150 + 142 * math.sin(a):.1f}" stroke="#7a5216" stroke-width="2"/>'
        for a in [i * math.pi / 24 for i in range(48)])
    return f"""<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 -14 400 328" width="400" height="328">
<defs>
 <linearGradient id="gold" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#fff4c8"/><stop offset=".35" stop-color="#e9c066"/><stop offset=".7" stop-color="#b07a26"/><stop offset="1" stop-color="#6e4712"/></linearGradient>
 <linearGradient id="goldtext" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#fffbe8"/><stop offset=".5" stop-color="#f3d58a"/><stop offset="1" stop-color="#c08a36"/></linearGradient>
 <radialGradient id="disc" cx=".5" cy=".38" r=".7"><stop offset="0" stop-color="#9fd6ff"/><stop offset=".45" stop-color="#3f74b8"/><stop offset="1" stop-color="#14254f"/></radialGradient>
 <filter id="shadow" x="-20%" y="-20%" width="140%" height="140%"><feDropShadow dx="0" dy="6" stdDeviation="7" flood-color="#000" flood-opacity=".6"/></filter>
</defs>
<g filter="url(#shadow)">
 <circle cx="200" cy="150" r="150" fill="url(#gold)"/>
 <circle cx="200" cy="150" r="146" fill="none" stroke="#6b4512" stroke-width="2"/>
 {ticks}{studs}
 <circle cx="200" cy="150" r="124" fill="url(#disc)" stroke="#5a3a0e" stroke-width="4"/>
 <clipPath id="inside"><circle cx="200" cy="150" r="122"/></clipPath>
 <g clip-path="url(#inside)">
  <g fill="#fff" opacity=".8"><circle cx="150" cy="70" r="1.6"/><circle cx="250" cy="62" r="1.2"/><circle cx="280" cy="96" r="1.4"/><circle cx="120" cy="104" r="1.1"/><circle cx="230" cy="88" r="1"/></g>
  <path d="M60,210 L120,176 L150,194 L205,150 L255,190 L285,172 L340,210 L340,290 L60,290 Z" fill="#2c4479"/>
  <path d="M205,150 L222,166 L212,163 L205,170 L197,162 L188,166 Z M120,176 L132,186 L124,184 L116,188 L110,183 Z M285,172 L296,181 L289,180 L282,185 L277,180 Z" fill="#eef5ff"/>
  <path d="M60,250 L130,214 L180,236 L230,208 L300,240 L340,226 L340,290 L60,290 Z" fill="#16264b"/>
 </g>
 <path d="M200,22 L212,60 L200,52 L188,60 Z" fill="url(#gold)" stroke="#6b4512" stroke-width="1.5"/>
 <path d="M10,128 L390,128 L372,150 L390,172 L10,172 L28,150 Z" fill="url(#gold)" stroke="#5a3a0e" stroke-width="2.5"/>
 <path d="M24,134 L376,134 L362,150 L376,166 L24,166 L38,150 Z" fill="#20130a" opacity=".92"/>
 <text x="200" y="162" text-anchor="middle" font-family="Palatino, 'Book Antiqua', Georgia, serif" font-weight="700" font-size="40" letter-spacing="6" fill="url(#goldtext)" stroke="#3a250a" stroke-width="1">FOREVER</text>
 <path d="M150,262 Q200,282 250,262 L242,276 Q200,292 158,276 Z" fill="url(#gold)" stroke="#5a3a0e" stroke-width="1.5"/>
</g>
</svg>
"""


# ---------------------------------------------------------------------------------------------- card vignettes
CW, CH = 480, 220


def knot(size=200, width=0.2, colors=("#a8d4ff", "#4a94ff", "#2458c4")):
    """The launcher's own mark: a three-cornered knot, for TrinityCore, the open-source server it logs in to (not a game's
    logo, and not the TrinityCore project's own). Three arcs of equal circles, each over one neighbour and under the other."""
    dist, r = 1.0, 1.3   # each circle's centre from the middle, and its radius
    tip = (1 + math.sqrt(4 * r * r - 3)) / 2     # two circles' outer crossing, from the middle
    cross = (1 - math.sqrt(4 * r * r - 3)) / 2   # and their inner one (negative: on the far side)
    k = size / (2 * (tip + width))
    cy = size / 2 + (tip - tip / 2) * k / 2       # the triangle's box, not its middle, in the centre
    at = lambda deg, d: (size / 2 + k * d * math.cos(math.radians(deg)), cy - k * d * math.sin(math.radians(deg)))
    dirs = [270, 30, 150]
    arcs, crossings = [], []
    for i, deg in enumerate(dirs):
        (x1, y1), (x2, y2) = at(deg + 60, tip), at(deg - 60, tip)
        arcs.append(f"M{x1:.2f} {y1:.2f}A{r * k:.2f} {r * k:.2f} 0 0 0 {x2:.2f} {y2:.2f}")
        crossings.append(at(dirs[(i + 2) % 3] + 180, cross))   # where arc i meets arc i + 1
    w = width * k
    masks, strokes = "", ""
    for i in range(3):
        x, y = crossings[i]
        masks += (f'<clipPath id="c{i}"><circle cx="{x:.2f}" cy="{y:.2f}" r="{w * 1.5:.2f}"/></clipPath>'
                  f'<mask id="m{i}" maskUnits="userSpaceOnUse" x="0" y="0" width="{size}" height="{size}"><rect width="{size}" height="{size}" fill="#fff"/>'
                  f'<path d="{arcs[(i + 1) % 3]}" fill="none" stroke="#000" stroke-width="{w * 1.7:.2f}" clip-path="url(#c{i})"/></mask>')
        strokes += f'<g mask="url(#m{i})"><path d="{arcs[i]}" fill="none" stroke="url(#k)" stroke-width="{w:.2f}" stroke-linecap="round"/></g>'
    a, b, c = colors
    return (f'<defs><linearGradient id="k" gradientUnits="userSpaceOnUse" x1="0" y1="0" x2="0" y2="{size}"><stop offset="0" stop-color="{a}"/>'
            f'<stop offset=".5" stop-color="{b}"/><stop offset="1" stop-color="{c}"/></linearGradient>{masks}</defs>{strokes}')


def logo():
    return f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 200 200">{knot()}</svg>\n'


def app_icon():
    """The app's icon, the mark on a dark tile: `make_art.py icon.svg`, then `npx @tauri-apps/cli icon` makes
    src-tauri/icons/ from it."""
    return ('<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1024 1024"><defs><linearGradient id="t" x1="0" y1="0" x2="0" y2="1">'
            '<stop offset="0" stop-color="#232838"/><stop offset="1" stop-color="#10131c"/></linearGradient></defs>'
            '<rect x="64" y="64" width="896" height="896" rx="200" fill="url(#t)"/>'
            '<rect x="70" y="70" width="884" height="884" rx="194" fill="none" stroke="#fff" stroke-opacity=".12" stroke-width="12"/>'
            f'<g transform="translate(152 152)">{knot(720)}</g></svg>\n')


def vignette(bg1, bg2, inner):
    return (f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {CW} {CH}" preserveAspectRatio="xMidYMid slice">'
            f'<defs><radialGradient id="bg" cx=".5" cy=".55" r=".75"><stop offset="0" stop-color="{bg1}"/>'
            f'<stop offset="1" stop-color="{bg2}"/></radialGradient>'
            f'<radialGradient id="glow" cx=".5" cy=".5" r=".5"><stop offset="0" stop-color="#fff" stop-opacity=".35"/>'
            f'<stop offset="1" stop-color="#fff" stop-opacity="0"/></radialGradient></defs>'
            f'<rect width="{CW}" height="{CH}" fill="url(#bg)"/>{inner}</svg>\n')


def sparkles(rng, color, n=26):
    return f'<g fill="{color}">' + "".join(
        f'<circle cx="{rng.uniform(0, CW):.0f}" cy="{rng.uniform(0, CH):.0f}" r="{rng.uniform(.8, 2.4):.1f}" opacity="{rng.uniform(.25, .8):.2f}"/>'
        for _ in range(n)) + "</g>"


def card_patchnotes():
    rng = random.Random(5)
    inner = sparkles(rng, "#ffd98a") + """
<circle cx="240" cy="115" r="120" fill="url(#glow)" opacity=".5"/>
<g transform="translate(150,30) rotate(-6 90 80)">
 <rect x="10" y="18" width="170" height="140" rx="4" fill="#efdcae"/>
 <rect x="10" y="18" width="170" height="140" rx="4" fill="none" stroke="#a5793d" stroke-width="3"/>
 <rect x="0" y="6" width="190" height="20" rx="10" fill="#c99a52"/><rect x="0" y="150" width="190" height="20" rx="10" fill="#c99a52"/>
 <circle cx="0" cy="16" r="10" fill="#8a5b26"/><circle cx="190" cy="16" r="10" fill="#8a5b26"/>
 <circle cx="0" cy="160" r="10" fill="#8a5b26"/><circle cx="190" cy="160" r="10" fill="#8a5b26"/>
 <g fill="#7a5a33" opacity=".75"><rect x="30" y="44" width="110" height="7" rx="3"/><rect x="30" y="62" width="130" height="5" rx="2"/>
 <rect x="30" y="76" width="120" height="5" rx="2"/><rect x="30" y="90" width="134" height="5" rx="2"/><rect x="30" y="104" width="90" height="5" rx="2"/></g>
 <circle cx="140" cy="126" r="16" fill="#b3312c"/><path d="M134,138 l-6,18 l10,-6 l4,10 l2,-20 Z" fill="#8f2420"/>
</g>
<g transform="translate(330,40) rotate(30)"><path d="M0,0 C20,20 26,60 10,110 L0,112 C-6,70 -10,30 0,0 Z" fill="#f4f1ea"/>
 <path d="M4,10 L6,108" stroke="#b9b2a4" stroke-width="2"/><path d="M6,108 L4,130" stroke="#2b2b2b" stroke-width="3"/></g>"""
    return vignette("#4a3417", "#130c06", inner)


def main():
    OUT.mkdir(parents=True, exist_ok=True)
    if sys.argv[1:]:   # the icon's SVG, to a file of its own: make_art.py icon.svg
        Path(sys.argv[1]).write_text(app_icon())
        return
    files = {
        "scene-kingdom.svg": scene_kingdom(), "scene-runegate.svg": scene_runegate(), "scene-winter.svg": scene_winter(), "emblem.svg": emblem(), "logo.svg": logo(),
        "card-patchnotes.svg": card_patchnotes(),
    }
    for name, text in files.items():
        (OUT / name).write_text(text)
        print(f"{name}: {len(text) // 1024} KiB")


if __name__ == "__main__":
    main()
