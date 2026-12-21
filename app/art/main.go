// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Command art draws the launcher's artwork as SVG into app/ui/art/: three backdrops, the launcher's logo, the
// game-logo emblem and the patch notes vignette; and the app's icon.
//
// All of it is original, drawn from shapes here (the repository carries no game artwork). Seeded, so a run without
// changes writes the same files, byte for byte (art_test.go holds it to the committed ones).
//
//	go run ./app/art            # rewrites app/ui/art/*.svg
//	go run ./app/art icon.svg   # the app icon's SVG; then `npx @tauri-apps/cli icon icon.svg` makes src-tauri/icons/
//
// Every product that feeds a sum is converted with float64(…): Go may otherwise fuse a multiply and an add into one
// instruction (arm64 does), which rounds once instead of twice and could move a coordinate across a rounding edge.
// For the same reason π is a variable: a constant expression would be computed exactly instead of in float64.
package main

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// pi is math.Pi as a float64 variable, so every expression with it is computed in float64 arithmetic.
var pi = math.Pi

// degToRad is π/180 computed in float64, as a degrees-to-radians conversion is.
var degToRad = pi / 180.0

const (
	W, H   = 1600, 1000
	CW, CH = 480, 220

	endG = "</g>"
	// red is the pennants' red
	red = "#b3261e"
)

func f0(x float64) string { return strconv.FormatFloat(x, 'f', 0, 64) }
func f1(x float64) string { return strconv.FormatFloat(x, 'f', 1, 64) }
func f2(x float64) string { return strconv.FormatFloat(x, 'f', 2, 64) }
func d(n int) string      { return strconv.Itoa(n) }

// fl is an int as a float, for brevity.
func fl(n int) float64 { return float64(n) }

// ridge is a mountain or hill silhouette from left to right at height y.
func ridge(r *rng, y, amp, step, rough int) string {
	type pt struct{ x, v float64 }
	var pts []pt
	x, v := -40.0, fl(y)
	for x <= fl(W+40) {
		v += r.uniform(fl(-rough), fl(rough))
		v = math.Max(fl(y-amp), math.Min(fl(y+amp), v))
		pts = append(pts, pt{x, v})
		x += r.uniform(float64(fl(step)*0.6), float64(fl(step)*1.4))
	}
	parts := make([]string, len(pts))
	for i, p := range pts {
		parts[i] = "L" + f0(p.x) + "," + f0(p.v)
	}
	return "M-40," + d(H) + " " + strings.Join(parts, " ") + " L" + d(W+40) + "," + d(H) + " Z"
}

// peaks are jagged peaks: the body path and the snow caps' path.
func peaks(r *rng, y, n, hmin, hmax int, snow bool) (body, caps string) {
	xs := make([]float64, n)
	for i := range xs {
		xs[i] = r.uniform(-100, fl(W+100))
	}
	slices.Sort(xs)
	fy := fl(y)
	// each peak is its own closed subpath so overlapping flanks never cancel out (nonzero winding)
	bodies := make([]string, 0, 1+len(xs))
	bodies = append(bodies, fmt.Sprintf("M-100,%d L-100,%d L%d,%d L%d,%d Z", H, y, W+100, y, W+100, H))
	var capList []string
	for _, x := range xs {
		top := fy - r.uniform(fl(hmin), fl(hmax))
		half := r.uniform(110, 230)
		u1 := r.uniform(-20, 20)
		u2 := r.uniform(-20, 20)
		bodies = append(bodies, "M"+f0(x-half)+","+d(y+2)+" L"+f0(x-float64(half*0.35))+","+f0((top+fy)/2+u1)+" "+
			"L"+f0(x)+","+f0(top)+" L"+f0(x+float64(half*0.4))+","+f0((top+fy)/2+u2)+" L"+f0(x+half)+","+d(y+2)+" Z")
		if snow {
			s := float64((fy - top) * 0.28)
			capList = append(
				capList,
				"M"+f0(x-float64(half*0.2))+","+f0(top+s)+" L"+f0(x)+","+f0(top)+" L"+f0(x+float64(half*0.2))+","+f0(top+s)+" "+
					"L"+f0(x+float64(half*0.06))+","+f0(top+float64(s*0.75))+" L"+f0(x-float64(half*0.05))+","+f0(top+float64(s*1.1))+" Z",
			)
		}
	}
	return strings.Join(bodies, " "), strings.Join(capList, " ")
}

func stars(r *rng, n, ymax int) string {
	var b strings.Builder
	for range n {
		cx := r.uniform(0, W)
		cy := r.uniform(0, fl(ymax))
		rad := r.choice([]float64{0.7, 0.9, 1.1, 1.4, 1.8})
		op := r.uniform(0.35, 1)
		b.WriteString(`<circle cx="` + f0(cx) + `" cy="` + f0(cy) + `" r="` + f1(rad) + `" opacity="` + f2(op) + `"/>`)
	}
	return b.String()
}

func svg(body string) string {
	return fmt.Sprintf(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" preserveAspectRatio="xMidYMid slice">`,
		W,
		H,
	) +
		body + "</svg>\n"
}

// ---------------------------------------------------------------------------------------------- high-fantasy scenes
// Warm, painterly high-fantasy in the spirit of classic MMO key art: chunky stylised trees, stone keeps with tall
// slate-blue roofs and gold finials, arcane gates. Generic genre motifs only: no real game's places, crests or logos.

// oak is a stylised round-canopied tree: a trunk, then clusters of circles from shadow to sunlit highlight.
func oak(r *rng, xi, yi, ri int) string {
	x, y, rad := fl(xi), fl(yi), fl(ri)
	var b strings.Builder
	b.WriteString(
		`<path d="M` + f0(x-float64(rad*.12)) + "," + f0(y) + " L" + f0(x-float64(rad*.06)) + "," + f0(y-float64(rad*1.1)) +
			" L" + f0(x+float64(rad*.08)) + "," + f0(y-float64(rad*1.1)) + " L" + f0(x+float64(rad*.14)) + "," + f0(y) + ` Z" fill="#3b2616"/>`,
	)
	cy := y - float64(rad*1.35)
	for layer, color := range []string{"#1f3d1c", "#2f5a26", "#4c7d33", "#7fae45"} {
		l := fl(layer)
		for range 7 - layer {
			a := r.uniform(0, float64(2*pi))
			dist := r.uniform(0, float64(rad*(0.62-float64(l*0.1))))
			cr := float64(rad*r.uniform(0.42, 0.62)) * (1 - float64(l*0.14))
			// highlights drift up and to the left, toward the light
			ox, oy := float64(fl(-layer*ri)*0.09), float64(fl(-layer*ri)*0.11)
			cx := x + float64(math.Cos(a)*dist) + ox
			ccy := cy + float64(float64(math.Sin(a)*dist)*0.75) + oy
			b.WriteString(`<circle cx="` + f0(cx) + `" cy="` + f0(ccy) + `" r="` + f0(cr) + `" fill="` + color + `"/>`)
		}
	}
	return b.String()
}

// tower is a round-looking stone tower with a tall conical roof, a gold finial and an optional pennant.
func tower(xi, base, wi, h, roof int, banner string) string {
	const roofColor, roofLight, stone, shade = "#2c5aa0", "#4f86d6", "#cdbb98", "#9c8a6a"
	x, w := fl(xi), fl(wi)
	top := base - h
	ft := fl(top)
	door := func(fill string) string {
		return `<rect x="` + f0(
			x+float64(w*.38),
		) + `" y="` + f0(
			ft+float64(fl(h)*.25),
		) + `" width="` + f0(
			math.Max(4, w*.2),
		) +
			`" height="` + f0(
			math.Max(8, w*.34),
		) + `" rx="3" fill="` + fill + `"/>`
	}
	out := `<rect x="` + d(
		xi,
	) + `" y="` + d(
		top,
	) + `" width="` + d(
		wi,
	) + `" height="` + d(
		h,
	) + `" fill="` + stone + `"/>` +
		`<rect x="` + f0(
		x+float64(w*.62),
	) + `" y="` + d(
		top,
	) + `" width="` + f0(
		w*.38,
	) + `" height="` + d(
		h,
	) + `" fill="` + shade + `"/>` +
		`<rect x="` + f0(
		x-float64(w*.08),
	) + `" y="` + d(
		top-6,
	) + `" width="` + f0(
		w*1.16,
	) + `" height="10" fill="` + shade + `"/>` +
		`<path d="M` + f0(
		x-float64(w*.14),
	) + "," + d(
		top-2,
	) + " L" + f0(
		x+w/2,
	) + "," + d(
		top-roof,
	) + " L" + f0(
		x+float64(w*1.14),
	) + "," + d(
		top-2,
	) + ` Z" fill="` + roofColor + `"/>` +
		`<path d="M` + f0(
		x-float64(w*.14),
	) + "," + d(
		top-2,
	) + " L" + f0(
		x+w/2,
	) + "," + d(
		top-roof,
	) + " L" + f0(
		x+float64(w*.42),
	) + "," + d(
		top-2,
	) + ` Z" fill="` + roofLight + `"/>` +
		`<circle cx="` + f0(
		x+w/2,
	) + `" cy="` + d(
		top-roof-4,
	) + `" r="4" fill="#f4cd6a"/>` +
		door(
			"#2a1d12",
		) +
		strings.Replace(
			door("#ffcf6b"),
			`"/>`,
			`" opacity=".75"/>`,
			1,
		)
	if banner != "" {
		fx, fy := x+w/2, fl(top-roof-4)
		out += `<path d="M` + f0(fx) + "," + f0(fy) + " V" + f0(fy-26) + `" stroke="#5a4320" stroke-width="2"/>` +
			`<path d="M` + f0(fx) + "," + f0(fy-26) + " L" + f0(fx+30) + "," + f0(fy-20) + " L" + f0(fx+22) + "," + f0(fy-15) +
			" L" + f0(fx+30) + "," + f0(fy-10) + " L" + f0(fx) + "," + f0(fy-12) + ` Z" fill="` + banner + `"/>`
	}
	return out
}

func wall(x0, x1, top, base int, stone, shade string) string {
	out := `<rect x="` + d(
		x0,
	) + `" y="` + d(
		top,
	) + `" width="` + d(
		x1-x0,
	) + `" height="` + d(
		base-top,
	) + `" fill="` + stone + `"/>` +
		`<rect x="` + d(
		x0,
	) + `" y="` + f0(
		fl(top)+float64(fl(base-top)*.55),
	) + `" width="` + d(
		x1-x0,
	) + `" height="` + f0(
		fl(base-top)*.45,
	) +
		`" fill="` + shade + `" opacity=".55"/>`
	for x := x0; x < x1-8; x += 18 {
		out += `<rect x="` + d(x) + `" y="` + d(top-10) + `" width="10" height="11" fill="` + stone + `"/>`
	}
	return out
}

func rays(cxi, cyi, n int, color string) string {
	length, spread := 1400.0, 0.09
	r := newRNG(3)
	cx, cy := fl(cxi), fl(cyi)
	var b strings.Builder
	for range n {
		a := r.uniform(float64(pi*0.95), float64(pi*2.05))
		w := r.uniform(float64(spread*0.4), spread)
		x1, y1 := cx+float64(math.Cos(a-w)*length), cy+float64(math.Sin(a-w)*length)
		x2, y2 := cx+float64(math.Cos(a+w)*length), cy+float64(math.Sin(a+w)*length)
		b.WriteString(
			`<path d="M` + d(cxi) + "," + d(cyi) + " L" + f0(x1) + "," + f0(y1) + " L" + f0(x2) + "," + f0(y2) + " Z" +
				`" fill="` + color + `" opacity="` + f2(r.uniform(.05, .14)) + `"/>`,
		)
	}
	return b.String()
}

func sceneKingdom() string {
	r := newRNG(101)
	p1, c1 := peaks(r, 600, 12, 140, 300, true)
	body := `
<defs>` + paintDefs + `
 <linearGradient id="sky" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#22427e"/><stop offset=".42" stop-color="#7d7fb4"/><stop offset=".68" stop-color="#f0a96a"/><stop offset="1" stop-color="#ffe0a0"/></linearGradient>
 <radialGradient id="sun" cx=".5" cy=".5" r=".5"><stop offset="0" stop-color="#fff6d8"/><stop offset=".25" stop-color="#ffe39a" stop-opacity=".9"/><stop offset="1" stop-color="#ffb35a" stop-opacity="0"/></radialGradient>
 <linearGradient id="haze" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#ffd59a" stop-opacity="0"/><stop offset="1" stop-color="#ffd59a" stop-opacity=".45"/></linearGradient>
 <linearGradient id="lake" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#f2c88a"/><stop offset=".3" stop-color="#6f9cc4"/><stop offset="1" stop-color="#21466e"/></linearGradient>
 <linearGradient id="grass" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#5f8f3a"/><stop offset="1" stop-color="#1f3a18"/></linearGradient>
</defs>
<rect width="` + d(W) + `" height="` + d(H) + `" fill="url(#sky)"/>
<g fill="#fff" opacity=".6">` + stars(r, 60, 220) + `</g>
` + rays(1060, 560, 16, "#fff1c4") + `
<circle cx="1060" cy="560" r="380" fill="url(#sun)"/>
`
	for range 8 {
		y, x := r.uniform(260, 470), r.uniform(-200, 1500)
		rx := r.uniform(140, 320)
		ry := r.uniform(14, 30)
		op := r.uniform(.18, .4)
		body += `<ellipse cx="` + f0(
			x,
		) + `" cy="` + f0(
			y,
		) + `" rx="` + f0(
			rx,
		) + `" ry="` + f0(
			ry,
		) + `" fill="#ffe7c2" opacity="` + f2(
			op,
		) + `"/>`
	}
	body += `<path d="` + p1 + `" fill="#7470a8"/><path d="` + c1 + `" fill="#fbe9d0" opacity=".85"/>`
	body += `<rect y="500" width="` + d(W) + `" height="160" fill="url(#haze)"/>`
	body += `<path d="` + ridge(r, 650, 30, 90, 18) + `" fill="#5d7f7a"/>`
	// lake
	body += `<rect y="660" width="` + d(W) + `" height="340" fill="url(#lake)"/>`
	type pt struct{ x, y float64 }
	lines := make([]pt, 26)
	for i := range lines {
		x := r.uniform(0, W)
		lines[i] = pt{x, r.uniform(680, 860)}
	}
	body += `<g stroke="#fff3d0" stroke-opacity=".35" stroke-width="2">`
	for _, p := range lines {
		body += `<line x1="` + f0(
			p.x,
		) + `" x2="` + f0(
			p.x+r.uniform(40, 160),
		) + `" y1="` + f0(
			p.y,
		) + `" y2="` + f0(
			p.y,
		) + `"/>`
	}
	body += endG
	// the hill and its city
	body += `<path d="M760,700 C860,560 1020,520 1160,520 C1300,520 1420,580 1540,700 Z" fill="#4f7d34"/>`
	body += `<path d="M760,700 C860,600 980,570 1080,570 C1000,600 900,650 880,700 Z" fill="#6e9b44" opacity=".7"/>`
	city := wall(870, 1440, 560, 640, "#c2ae88", "#8f7d5e")
	for _, t := range []struct {
		banner string
		x      int
		w      int
		h      int
		roof   int
	}{
		{x: 880, w: 46, h: 150, roof: 90, banner: red},
		{x: 960, w: 38, h: 120, roof: 70, banner: ""},
		{x: 1030, w: 60, h: 220, roof: 140, banner: "#2c5aa0"},
		{x: 1110, w: 34, h: 110, roof: 64, banner: ""},
		{x: 1160, w: 54, h: 260, roof: 170, banner: red},
		{x: 1240, w: 40, h: 140, roof: 80, banner: ""},
		{x: 1300, w: 50, h: 190, roof: 120, banner: "#2c5aa0"},
		{x: 1380, w: 44, h: 130, roof: 80, banner: red},
	} {
		city += tower(t.x, 600, t.w, t.h, t.roof, t.banner)
	}
	// the great hall's gable roof in front
	city += `<path d="M1060,600 L1060,520 L1140,470 L1220,520 L1220,600 Z" fill="#d8c7a2"/>` +
		`<path d="M1048,524 L1140,450 L1232,524 Z" fill="#2c5aa0"/><path d="M1048,524 L1140,450 L1140,524 Z" fill="#4f86d6"/>` +
		`<circle cx="1140" cy="540" r="16" fill="#2a1d12"/><circle cx="1140" cy="540" r="13" fill="#ffcf6b" opacity=".8"/>`
	city += wall(900, 1420, 620, 700, "#b8a27a", "#7f6c4c")
	city += `<path d="M1120,700 L1120,660 Q1140,640 1160,660 L1160,700 Z" fill="#3a2a18"/>`
	body += city
	// the city in the lake
	body += `<g opacity=".22" transform="translate(0,1400) scale(1,-1)"><clipPath id="rc"><rect y="700" width="` + d(
		W,
	) + `" height="300"/></clipPath>` +
		`<g clip-path="url(#rc)">` + wall(
		870,
		1440,
		560,
		700,
		"#c2ae88",
		"#8f7d5e",
	) + `</g></g>`
	// birds
	for range 7 {
		x := r.uniform(500, 1000)
		y := r.uniform(300, 440)
		s := r.uniform(.7, 1.3)
		body += `<path d="M` + f0(
			x,
		) + "," + f0(
			y,
		) + " q" + f1(
			8*s,
		) + "," + f1(
			-7*s,
		) + " " + f1(
			16*s,
		) + ",0 q" + f1(
			8*s,
		) + "," + f1(
			-7*s,
		) + " " + f1(
			16*s,
		) + `,0" ` +
			`fill="none" stroke="#3a2a3a" stroke-width="` + f1(
			2.2*s,
		) + `" stroke-linecap="round"/>`
	}
	// foreground: grassy banks, a road and oaks framing the view
	body += `<path d="M-40,1000 L-40,760 C160,720 380,740 560,800 C700,850 760,930 820,1000 Z" fill="url(#grass)"/>`
	body += `<path d="M1600,1000 L1600,780 C1480,760 1380,790 1300,840 C1240,880 1220,950 1200,1000 Z" fill="url(#grass)"/>`
	body += `<path d="M360,1000 C420,900 520,840 640,800 C560,850 500,920 470,1000 Z" fill="#b59a6a" opacity=".8"/>`
	for _, o := range [][3]int{{80, 900, 150}, {250, 860, 110}, {-20, 820, 120}, {1480, 900, 150}, {1340, 910, 100}, {1580, 820, 120}} {
		body += oak(r, o[0], o[1], o[2])
	}
	body += `<g fill="#ffe7a0">`
	for range 40 {
		cx := r.uniform(0, W)
		cy := r.uniform(500, 950)
		rad := r.uniform(1, 2.6)
		op := r.uniform(.3, .8)
		body += `<circle cx="` + f0(cx) + `" cy="` + f0(cy) + `" r="` + f1(rad) + `" opacity="` + f2(op) + `"/>`
	}
	body += endG
	return svg(finish(body))
}

func sceneRunegate() string {
	r := newRNG(202)
	const cx, cy = 980, 560
	fcx := fl(cx)
	body := `
<defs>` + paintDefs + `
 <linearGradient id="sky" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#0e0820"/><stop offset=".5" stop-color="#3a1d5c"/><stop offset="1" stop-color="#7a3f6a"/></linearGradient>
 <radialGradient id="portal" cx=".5" cy=".5" r=".5"><stop offset="0" stop-color="#e6fff0"/><stop offset=".25" stop-color="#7dffb0"/><stop offset=".6" stop-color="#7a3cff"/><stop offset="1" stop-color="#2a0a5a"/></radialGradient>
 <radialGradient id="spill" cx=".5" cy=".5" r=".5"><stop offset="0" stop-color="#8affc0" stop-opacity=".55"/><stop offset="1" stop-color="#8affc0" stop-opacity="0"/></radialGradient>
 <radialGradient id="fire" cx=".5" cy=".7" r=".6"><stop offset="0" stop-color="#fff2b0"/><stop offset=".4" stop-color="#ff9a2a"/><stop offset="1" stop-color="#c2280a" stop-opacity="0"/></radialGradient>
 <linearGradient id="stone" x1="0" y1="0" x2="1" y2="0"><stop offset="0" stop-color="#6d6270"/><stop offset=".6" stop-color="#4b4152"/><stop offset="1" stop-color="#2e2634"/></linearGradient>
 <filter id="blur" x="-30%" y="-30%" width="160%" height="160%"><feGaussianBlur stdDeviation="10"/></filter>
</defs>
<rect width="` + d(W) + `" height="` + d(H) + `" fill="url(#sky)"/>
<g fill="#fff">` + stars(r, 200, 520) + `</g>
<circle cx="300" cy="200" r="60" fill="#f2e7ff" opacity=".85"/><circle cx="322" cy="188" r="56" fill="#1a0e30" opacity=".9"/>
<path d="` + ridge(r, 640, 60, 110, 40) + `" fill="#2c1840"/>
`
	// floating rocks
	for _, k := range [][3]int{{520, 300, 40}, {1340, 250, 55}, {1460, 420, 28}, {640, 180, 22}, {1200, 140, 18}} {
		x, y, rr := k[0], k[1], k[2]
		fx, fy, fr := fl(x), fl(y), fl(rr)
		top := `M` + d(
			x-rr,
		) + "," + d(
			y,
		) + " L" + f0(
			fx-float64(fr*.6),
		) + "," + f0(
			fy-float64(fr*.5),
		) + " L" + f0(
			fx+float64(fr*.5),
		) + "," + f0(
			fy-float64(fr*.6),
		) + " L" + d(
			x+rr,
		) + "," + d(
			y,
		)
		body += `<path d="` + top + " L" + f0(
			fx+float64(fr*.2),
		) + "," + f0(
			fy+float64(fr*1.3),
		) + ` Z" fill="#3a2a48"/><path d="` + top + ` Z" fill="#7d6a8a"/>`
	}
	// the light the gate throws
	body += `<ellipse cx="` + d(cx) + `" cy="` + d(cy+40) + `" rx="520" ry="380" fill="url(#spill)"/>`
	// gate: two pillars of blocks and a round arch
	for _, px := range []int{cx - 260, cx + 170} {
		for i := range 8 {
			by := 760 - (i+1)*62
			bw := 90 + r.uniform(-6, 6)
			bx := fl(px) + r.uniform(-4, 4)
			body += `<rect x="` + f0(
				bx,
			) + `" y="` + d(
				by,
			) + `" width="` + f0(
				bw,
			) + `" height="58" rx="4" fill="url(#stone)" stroke="#1d1622" stroke-width="3"/>`
		}
		// glowing runes
		for i := range 4 {
			gy := 720 - i*110
			body += `<path d="M` + d(
				px+35,
			) + "," + d(
				gy,
			) + ` l10,-22 l10,22 m-16,-8 h12" fill="none" stroke="#7dffd0" stroke-width="3" ` +
				`stroke-linecap="round" opacity=".9"/>`
		}
	}
	arch := make([]string, 0, 11)
	for i := range 11 {
		a0 := pi + float64(fl(i)*pi)/11
		a1 := pi + float64(fl(i+1)*pi)/11
		ro, ri := 300.0, 220.0
		pts := [4][2]float64{
			{fcx + float64(ro*math.Cos(a0)), 268 + float64(ro*math.Sin(a0)) + 30},
			{fcx + float64(ro*math.Cos(a1)), 268 + float64(ro*math.Sin(a1)) + 30},
			{fcx + float64(ri*math.Cos(a1)), 268 + float64(ri*math.Sin(a1)) + 30},
			{fcx + float64(ri*math.Cos(a0)), 268 + float64(ri*math.Sin(a0)) + 30},
		}
		parts := make([]string, len(pts))
		for j, p := range pts {
			parts[j] = f0(p[0]) + "," + f0(p[1]+200)
		}
		arch = append(arch, "M"+strings.Join(parts, " L")+" Z")
	}
	body += `<path d="` + strings.Join(arch, " ") + `" fill="url(#stone)" stroke="#1d1622" stroke-width="3"/>`
	body += `<path d="M` + d(
		cx-140,
	) + "," + d(
		cy-120,
	) + " L" + d(
		cx-120,
	) + "," + d(
		cy-160,
	) + " L" + d(
		cx+120,
	) + "," + d(
		cy-160,
	) + " L" + d(
		cx+140,
	) + "," + d(
		cy-120,
	) + ` Z" fill="#7dffd0" opacity="0"/>`
	// the swirl
	body += `<ellipse cx="` + d(
		cx-45,
	) + `" cy="` + d(
		cy+20,
	) + `" rx="170" ry="210" fill="url(#portal)" filter="url(#blur)"/>`
	body += `<ellipse cx="` + d(cx-45) + `" cy="` + d(cy+20) + `" rx="160" ry="200" fill="url(#portal)" opacity=".85"/>`
	sw := make([]string, 0, 5)
	for k := range 5 {
		parts := make([]string, 60)
		for t := range 60 {
			a := float64(fl(t)*0.22) + float64(fl(k)*1.25)
			rad := 6 + float64(fl(t)*2.6)
			x := fl(cx-45) + float64(float64(math.Cos(a)*rad)*0.82)
			y := fl(cy+20) + float64(math.Sin(a)*rad)
			parts[t] = f0(x) + "," + f0(y)
		}
		sw = append(sw, "M"+strings.Join(parts, " L"))
	}
	body += `<path d="` + strings.Join(
		sw,
		" ",
	) + `" fill="none" stroke="#e8fff4" stroke-width="3" opacity=".45" stroke-linecap="round"/>`
	// ground, braziers
	body += `<path d="M-40,1000 L-40,760 C300,730 700,770 980,770 C1260,770 1400,740 1640,760 L1640,1000 Z" fill="#2a1a24"/>`
	body += `<g stroke="#120a10" stroke-width="3" fill="none" opacity=".7"><path d="M700,820 l60,30 l-20,40 l70,30"/><path d="M1200,830 l-50,40 l30,30"/><path d="M300,880 l80,10 l40,50"/></g>`
	for _, bx := range []int{cx - 420, cx + 330} {
		body += `<circle cx="` + d(bx+30) + `" cy="700" r="110" fill="url(#fire)" opacity=".45"/>` +
			`<path d="M` + d(bx) + ",760 L" + d(bx+10) + ",700 L" + d(bx+50) + ",700 L" + d(bx+60) + `,760 Z" fill="#3a2a30"/>` +
			`<rect x="` + d(bx-6) + `" y="690" width="72" height="14" rx="4" fill="#5a4048"/>` +
			`<path d="M` + d(bx+6) + ",690 C" + d(bx+6) + ",650 " + d(bx+26) + ",640 " + d(bx+30) + ",600 C" + d(bx+40) + ",640 " + d(bx+56) + ",650 " + d(bx+54) + `,690 Z" fill="url(#fire)"/>`
	}
	body += `<g fill="#9affc8">`
	for range 60 {
		x := r.uniform(600, 1300)
		y := r.uniform(300, 900)
		rad := r.uniform(1, 3)
		op := r.uniform(.3, .9)
		body += `<circle cx="` + f0(x) + `" cy="` + f0(y) + `" r="` + f1(rad) + `" opacity="` + f2(op) + `"/>`
	}
	body += endG
	return svg(finish(body))
}

// ---------------------------------------------------------------------------------------------- painterly finish
// WoW's key art is painted: soft edges, atmospheric depth, film grain, light pooling in the middle. These helpers give
// the flat shapes some of that: a displacement filter that roughens edges like brush strokes, grain, a vignette.

const paintDefs = `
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
`

// finish lays grain and a vignette over a scene.
func finish(body string) string {
	return body + fmt.Sprintf(
		`<rect width="%d" height="%d" filter="url(#grain)"/><rect width="%d" height="%d" fill="url(#vig)"/>`,
		W,
		H,
		W,
		H,
	)
}

// shadedPeaks are peaks with a lit face and a shadowed face, snow on both: the painted-mountain look. The light is
// always from the left here.
func shadedPeaks(r *rng, yi, n, hmin, hmax int, lit, shadow, snowLit, snowShadow string) string {
	y := fl(yi)
	out := make([]string, 0, 1+4*n)
	out = append(out,
		`<rect x="-100" y="`+d(yi)+`" width="`+d(W+200)+`" height="`+d(H-yi)+`" fill="`+shadow+`"/>`,
	)
	xs := make([]float64, n)
	for i := range xs {
		xs[i] = r.uniform(-150, W+150)
	}
	slices.Sort(xs)
	for _, x := range xs {
		top := y - r.uniform(fl(hmin), fl(hmax))
		half := r.uniform(150, 280)
		lx, rx := x-half, x+float64(half*r.uniform(.8, 1.2))
		ml0 := x - float64(half*.45)
		ml1 := (top+y)/2 + r.uniform(-25, 25)
		mr0 := x + float64(half*.5)
		mr1 := (top+y)/2 + r.uniform(-25, 25)
		ridgeX := x + r.uniform(-18, 18)
		out = append(
			out,
			`<path d="M`+f0(
				lx,
			)+","+d(
				yi+2,
			)+" L"+f0(
				ml0,
			)+","+f0(
				ml1,
			)+" L"+f0(
				x,
			)+","+f0(
				top,
			)+" L"+f0(
				ridgeX,
			)+","+d(
				yi+2,
			)+` Z" fill="`+lit+`"/>`,
			`<path d="M`+f0(
				x,
			)+","+f0(
				top,
			)+" L"+f0(
				mr0,
			)+","+f0(
				mr1,
			)+" L"+f0(
				rx,
			)+","+d(
				yi+2,
			)+" L"+f0(
				ridgeX,
			)+","+d(
				yi+2,
			)+` Z" fill="`+shadow+`"/>`,
		)
		// snow caps: one polygon per face, down the outer slope, then a wavy snow line back to the ridge
		dd := float64((y - top) * r.uniform(.3, .42))
		sl0, sl1 := x-float64((x-ml0)*dd)/(ml1-top+1e-6), top+dd
		sr0, sr1 := x+float64((mr0-x)*dd)/(mr1-top+1e-6), top+float64(dd*1.05)
		wavL, wavR := make([]string, 0, 4), make([]string, 0, 4)
		for _, t := range []float64{.2, .4, .6, .8} {
			wavL = append(
				wavL,
				"L"+f0(sl0+float64((ridgeX-sl0)*t))+","+f0(top+float64(dd*(1+float64(.18*math.Sin(float64(t*9)+x))))),
			)
		}
		for _, t := range []float64{.2, .4, .6, .8} {
			wavR = append(
				wavR,
				"L"+f0(sr0+float64((ridgeX-sr0)*t))+","+f0(top+float64(dd*(1.05+float64(.16*math.Cos(float64(t*8)+x))))),
			)
		}
		out = append(
			out,
			`<path d="M`+f0(
				x,
			)+","+f0(
				top,
			)+" L"+f0(
				sl0,
			)+","+f0(
				sl1,
			)+" "+strings.Join(
				wavL,
				" ",
			)+" L"+f0(
				ridgeX,
			)+","+f0(
				top+float64(dd*1.15),
			)+` Z" fill="`+snowLit+`"/>`,
			`<path d="M`+f0(
				x,
			)+","+f0(
				top,
			)+" L"+f0(
				sr0,
			)+","+f0(
				sr1,
			)+" "+strings.Join(
				wavR,
				" ",
			)+" L"+f0(
				ridgeX,
			)+","+f0(
				top+float64(dd*1.15),
			)+` Z" fill="`+snowShadow+`"/>`,
		)
	}
	return strings.Join(out, "")
}

// snowyPines are pines with snow lying on each tier; avoid is an x span left clear.
func snowyPines(r *rng, yi, n, hmin, hmax int, body, snow string, avoid [2]float64) string {
	var outB, outS []string
	for range n {
		x := r.uniform(-30, W+30)
		if avoid[0] <= x && x <= avoid[1] {
			continue
		}
		hh := r.uniform(fl(hmin), fl(hmax))
		base := fl(yi) + r.uniform(-30, 30)
		wd := float64(hh * 0.3)
		const tiers = 5
		ptsL, ptsR := make([][2]float64, 0, 2*tiers), make([][2]float64, 0, 2*tiers)
		for i := range tiers {
			ty := base - float64(hh*0.1) - float64(float64(fl(i)*hh)*0.18)
			tw := wd * (1 - fl(i)/(tiers+0.6))
			ptsL = append(ptsL, [2]float64{x - tw, ty}, [2]float64{x - float64(tw*.4), ty - float64(hh*.13)})
			ptsR = append([][2]float64{{x + float64(tw*.4), ty - float64(hh*.13)}, {x + tw, ty}}, ptsR...)
			// snow along the top of the tier, lit side bigger
			outS = append(
				outS,
				"M"+f0(
					x-float64(tw*.95),
				)+","+f0(
					ty-1,
				)+" Q"+f0(
					x-float64(tw*.55),
				)+","+f0(
					ty-float64(hh*.07),
				)+" "+f0(
					x-float64(tw*.2),
				)+","+f0(
					ty-float64(hh*.12),
				)+" "+
					"L"+f0(
					x+float64(tw*.15),
				)+","+f0(
					ty-float64(hh*.1),
				)+" Q"+f0(
					x-float64(tw*.3),
				)+","+f0(
					ty-float64(hh*.04),
				)+" "+f0(
					x-float64(tw*.95),
				)+","+f0(
					ty-1,
				)+" Z",
			)
		}
		join := func(ps [][2]float64) string {
			s := make([]string, len(ps))
			for i, p := range ps {
				s[i] = "L" + f0(p[0]) + "," + f0(p[1])
			}
			return strings.Join(s, " ")
		}
		outB = append(outB, "M"+f0(x-3)+","+f0(base)+" L"+f0(x-3)+","+f0(base-float64(hh*.1))+" "+join(ptsL)+
			" L"+f0(x)+","+f0(base-hh)+" "+join(ptsR)+
			" L"+f0(x+3)+","+f0(base-float64(hh*.1))+" L"+f0(x+3)+","+f0(base)+" Z")
	}
	return `<path d="` + strings.Join(
		outB,
		" ",
	) + `" fill="` + body + `"/><path d="` + strings.Join(
		outS,
		" ",
	) + `" fill="` + snow + `"/>`
}

func mist(yi, hi int, color string, opacity float64, seed uint32) string {
	r := newRNG(seed)
	h := fl(hi)
	out := `<g filter="url(#mist)">`
	for range 9 {
		cx := r.uniform(-100, W+100)
		cy := fl(yi) + r.uniform(-h/3, h/3)
		rx := r.uniform(220, 520)
		ry := r.uniform(float64(h*.25), float64(h*.5))
		op := opacity * r.uniform(.6, 1)
		out += `<ellipse cx="` + f0(
			cx,
		) + `" cy="` + f0(
			cy,
		) + `" rx="` + f0(
			rx,
		) + `" ry="` + f0(
			ry,
		) + `" fill="` + color + `" opacity="` + f2(
			op,
		) + `"/>`
	}
	return out + endG
}

func sceneWinter() string {
	r := newRNG(404)
	body := `
<defs>` + paintDefs + `
 <linearGradient id="sky" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#0d1430"/><stop offset=".45" stop-color="#2b2f63"/><stop offset=".72" stop-color="#5a4f8a"/><stop offset="1" stop-color="#8d7fb0"/></linearGradient>
 <radialGradient id="glow" cx=".5" cy=".5" r=".5"><stop offset="0" stop-color="#ffd9b0" stop-opacity=".55"/><stop offset=".4" stop-color="#c79ad8" stop-opacity=".25"/><stop offset="1" stop-color="#c79ad8" stop-opacity="0"/></radialGradient>
 <radialGradient id="lamp" cx=".5" cy=".5" r=".5"><stop offset="0" stop-color="#ffcf7a" stop-opacity=".9"/><stop offset=".3" stop-color="#ff9a3c" stop-opacity=".35"/><stop offset="1" stop-color="#ff9a3c" stop-opacity="0"/></radialGradient>
 <linearGradient id="snowfield" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#9aa6d0"/><stop offset=".5" stop-color="#5d6594"/><stop offset="1" stop-color="#262a4a"/></linearGradient>
</defs>
<rect width="` + d(W) + `" height="` + d(H) + `" fill="url(#sky)"/>
<g fill="#fff">` + stars(r, 160, 380) + `</g>
<ellipse cx="980" cy="520" rx="760" ry="420" fill="url(#glow)"/>
`
	// clouds catching the last light
	body += mist(300, 120, "#e8c6d8", .35, 1)
	body += `<g filter="url(#far)">` + shadedPeaks(
		r,
		600,
		9,
		200,
		380,
		"#8a86b8",
		"#5d5a8e",
		"#f1e6f2",
		"#b3aed3",
	) + `</g>`
	body += mist(590, 110, "#cfc6e6", .55, 2)
	body += `<g filter="url(#far)">` + shadedPeaks(
		r,
		690,
		12,
		90,
		220,
		"#5f6496",
		"#3d4170",
		"#d9dcf0",
		"#8f95c2",
	) + `</g>`
	body += mist(690, 90, "#b9bde0", .5, 3)
	body += `<g filter="url(#brush)">` + snowyPines(
		r,
		770,
		70,
		70,
		150,
		"#2a2f55",
		"#a9b2dc",
		[2]float64{1120, 1300},
	) + `</g>`
	body += mist(790, 80, "#9aa3d0", .45, 4)
	body += `<path d="` + ridge(r, 850, 25, 70, 14) + `" fill="url(#snowfield)"/>`
	// a lantern by a path into the trees
	body += `<ellipse cx="1210" cy="820" rx="190" ry="140" fill="url(#lamp)"/>` +
		`<path d="M1060,1000 C1120,930 1170,880 1210,850 C1200,880 1180,940 1170,1000 Z" fill="#c9cce8" opacity=".55"/>` +
		`<rect x="1206" y="760" width="7" height="90" fill="#1a1628"/><rect x="1196" y="742" width="26" height="26" rx="4" fill="#1a1628"/>` +
		`<rect x="1201" y="747" width="16" height="16" rx="2" fill="#ffd38a"/>`
	body += `<g filter="url(#brush)">` + snowyPines(
		r,
		960,
		26,
		220,
		420,
		"#161a36",
		"#7f88b8",
		[2]float64{380, 1100},
	) + `</g>`
	// falling snow
	body += `<g fill="#fff">`
	for range 140 {
		cx := r.uniform(0, W)
		cy := r.uniform(0, H)
		rad := r.uniform(.8, 2.6)
		op := r.uniform(.25, .75)
		body += `<circle cx="` + f0(cx) + `" cy="` + f0(cy) + `" r="` + f1(rad) + `" opacity="` + f2(op) + `"/>`
	}
	body += endG
	return svg(finish(body))
}

// emblem is the game-logo badge above Play: a gold ring with runic studs around a twilight sky disc, FOREVER on a gold
// banner across it. Original to this launcher; text is drawn by the system serif font.
func emblem() string {
	var studs, ticks strings.Builder
	for i := range 16 {
		a := float64(fl(i)*pi) / 8
		studs.WriteString(
			`<circle cx="` + f1(
				200+float64(150*math.Cos(a)),
			) + `" cy="` + f1(
				150+float64(150*math.Sin(a)),
			) + `" r="5" fill="#ffe6a0" stroke="#6b4512" stroke-width="1.5"/>`,
		)
	}
	for i := range 48 {
		a := float64(fl(i)*pi) / 24
		ticks.WriteString(
			`<path d="M` + f1(
				200+float64(132*math.Cos(a)),
			) + "," + f1(
				150+float64(132*math.Sin(a)),
			) + " L" + f1(
				200+float64(142*math.Cos(a)),
			) + "," + f1(
				150+float64(142*math.Sin(a)),
			) + `" stroke="#7a5216" stroke-width="2"/>`,
		)
	}
	return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 -14 400 328" width="400" height="328">
<defs>
 <linearGradient id="gold" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#fff4c8"/><stop offset=".35" stop-color="#e9c066"/><stop offset=".7" stop-color="#b07a26"/><stop offset="1" stop-color="#6e4712"/></linearGradient>
 <linearGradient id="goldtext" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#fffbe8"/><stop offset=".5" stop-color="#f3d58a"/><stop offset="1" stop-color="#c08a36"/></linearGradient>
 <radialGradient id="disc" cx=".5" cy=".38" r=".7"><stop offset="0" stop-color="#9fd6ff"/><stop offset=".45" stop-color="#3f74b8"/><stop offset="1" stop-color="#14254f"/></radialGradient>
 <filter id="shadow" x="-20%" y="-20%" width="140%" height="140%"><feDropShadow dx="0" dy="6" stdDeviation="7" flood-color="#000" flood-opacity=".6"/></filter>
</defs>
<g filter="url(#shadow)">
 <circle cx="200" cy="150" r="150" fill="url(#gold)"/>
 <circle cx="200" cy="150" r="146" fill="none" stroke="#6b4512" stroke-width="2"/>
 ` + ticks.String() + studs.String() + `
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
`
}

// ---------------------------------------------------------------------------------------------- card vignettes

// knot is the launcher's own mark: a three-cornered knot, for TrinityCore, the open-source server it logs in to (not a
// game's logo, and not the TrinityCore project's own). Three arcs of equal circles, each over one neighbor and under
// the other.
func knot(sizeI int) string {
	size, width := fl(sizeI), 0.2
	a, b, c := "#a8d4ff", "#4a94ff", "#2458c4"
	r := 1.3                                               // each circle's radius; their centers are 1 from the middle
	root := math.Sqrt(float64(float64(4*r)*r) - 3)         //
	tip := (1 + root) / 2                                  // two circles' outer crossing, from the middle
	cross := (1 - root) / 2                                // and their inner one (negative: on the far side)
	k := size / (2 * (tip + width))                        //
	cy := size/2 + float64(float64((tip-tip/2)*k)/2)       // the triangle's box, not its middle, in the center
	at := func(deg int, dist float64) (float64, float64) { //
		rad := float64(fl(deg) * degToRad)
		return size/2 + float64(float64(k*dist)*math.Cos(rad)), cy - float64(float64(k*dist)*math.Sin(rad))
	}
	dirs := []int{270, 30, 150}
	arcs := make([]string, 0, len(dirs))
	crossings := make([][2]float64, 0, len(dirs))
	for i, deg := range dirs {
		x1, y1 := at(deg+60, tip)
		x2, y2 := at(deg-60, tip)
		arcs = append(arcs, "M"+f2(x1)+" "+f2(y1)+"A"+f2(r*k)+" "+f2(r*k)+" 0 0 0 "+f2(x2)+" "+f2(y2))
		x, y := at(dirs[(i+2)%3]+180, cross) // where arc i meets arc i + 1
		crossings = append(crossings, [2]float64{x, y})
	}
	w := width * k
	var masks, strokes string
	for i := range 3 {
		x, y := crossings[i][0], crossings[i][1]
		masks += `<clipPath id="c` + d(
			i,
		) + `"><circle cx="` + f2(
			x,
		) + `" cy="` + f2(
			y,
		) + `" r="` + f2(
			w*1.5,
		) + `"/></clipPath>` +
			`<mask id="m` + d(
			i,
		) + `" maskUnits="userSpaceOnUse" x="0" y="0" width="` + d(
			sizeI,
		) + `" height="` + d(
			sizeI,
		) + `"><rect width="` + d(
			sizeI,
		) + `" height="` + d(
			sizeI,
		) + `" fill="#fff"/>` +
			`<path d="` + arcs[(i+1)%3] + `" fill="none" stroke="#000" stroke-width="` + f2(
			w*1.7,
		) + `" clip-path="url(#c` + d(
			i,
		) + `)"/></mask>`
		strokes += `<g mask="url(#m` + d(
			i,
		) + `)"><path d="` + arcs[i] + `" fill="none" stroke="url(#k)" stroke-width="` + f2(
			w,
		) + `" stroke-linecap="round"/></g>`
	}
	return `<defs><linearGradient id="k" gradientUnits="userSpaceOnUse" x1="0" y1="0" x2="0" y2="` + d(
		sizeI,
	) + `"><stop offset="0" stop-color="` + a + `"/>` +
		`<stop offset=".5" stop-color="` + b + `"/><stop offset="1" stop-color="` + c + `"/></linearGradient>` + masks + `</defs>` + strokes
}

func logo() string {
	return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 200 200">` + knot(200) + "</svg>\n"
}

// appIcon is the app's icon, the mark on a dark tile.
func appIcon() string {
	return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1024 1024"><defs><linearGradient id="t" x1="0" y1="0" x2="0" y2="1">` +
		`<stop offset="0" stop-color="#232838"/><stop offset="1" stop-color="#10131c"/></linearGradient></defs>` +
		`<rect x="64" y="64" width="896" height="896" rx="200" fill="url(#t)"/>` +
		`<rect x="70" y="70" width="884" height="884" rx="194" fill="none" stroke="#fff" stroke-opacity=".12" stroke-width="12"/>` +
		`<g transform="translate(152 152)">` + knot(
		720,
	) + "</g></svg>\n"
}

func vignette(bg1, bg2, inner string) string {
	return fmt.Sprintf(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" preserveAspectRatio="xMidYMid slice">`,
		CW,
		CH,
	) +
		`<defs><radialGradient id="bg" cx=".5" cy=".55" r=".75"><stop offset="0" stop-color="` + bg1 + `"/>` +
		`<stop offset="1" stop-color="` + bg2 + `"/></radialGradient>` +
		`<radialGradient id="glow" cx=".5" cy=".5" r=".5"><stop offset="0" stop-color="#fff" stop-opacity=".35"/>` +
		`<stop offset="1" stop-color="#fff" stop-opacity="0"/></radialGradient></defs>` +
		fmt.Sprintf(
			`<rect width="%d" height="%d" fill="url(#bg)"/>`,
			CW,
			CH,
		) + inner + "</svg>\n"
}

func sparkles(r *rng, color string, n int) string {
	out := `<g fill="` + color + `">`
	for range n {
		cx := r.uniform(0, CW)
		cy := r.uniform(0, CH)
		rad := r.uniform(.8, 2.4)
		op := r.uniform(.25, .8)
		out += `<circle cx="` + f0(cx) + `" cy="` + f0(cy) + `" r="` + f1(rad) + `" opacity="` + f2(op) + `"/>`
	}
	return out + endG
}

func cardPatchnotes() string {
	r := newRNG(5)
	inner := sparkles(r, "#ffd98a", 26) + `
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
 <path d="M4,10 L6,108" stroke="#b9b2a4" stroke-width="2"/><path d="M6,108 L4,130" stroke="#2b2b2b" stroke-width="3"/></g>`
	return vignette("#4a3417", "#130c06", inner)
}

// files are the art's files in app/ui/art, in the order they are written.
func files() [][2]string {
	return [][2]string{
		{"scene-kingdom.svg", sceneKingdom()},
		{"scene-runegate.svg", sceneRunegate()},
		{"scene-winter.svg", sceneWinter()},
		{"emblem.svg", emblem()},
		{"logo.svg", logo()},
		{"card-patchnotes.svg", cardPatchnotes()},
	}
}

// outDir is app/ui/art, next to this source file's folder.
func outDir() string {
	_, self, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(self), "..", "ui", "art")
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "art:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) > 0 { // the icon's SVG, to a file of its own: go run ./app/art icon.svg
		return os.WriteFile(args[0], []byte(appIcon()), 0o644) //nolint:gosec // committed artwork, read by everyone
	}
	out := outDir()
	if err := os.MkdirAll(out, 0o755); err != nil { //nolint:gosec // a folder in the repository
		return err
	}
	for _, f := range files() {
		//nolint:gosec // committed artwork, read by everyone
		if err := os.WriteFile(filepath.Join(out, f[0]), []byte(f[1]), 0o644); err != nil {
			return err
		}
		fmt.Printf("%s: %d KiB\n", f[0], len(f[1])/1024)
	}
	return nil
}
