package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"math"
	"sort"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"
)

// drawMesh draws the mesh: the stick in the middle, the routers on a ring
// around it, the end devices on an outer ring next to their parent. A link
// is coloured and as thick as its link quality (the weaker of the two
// sides, where both report it), and labelled with it. Parent–child links
// are solid; links between routers are faint.

const (
	meshW, meshH = 1600, 1200
)

var (
	meshBG     = color.RGBA{0x1c, 0x1e, 0x24, 0xff}
	meshText   = color.RGBA{0xe8, 0xe8, 0xe8, 0xff}
	meshDim    = color.RGBA{0x9a, 0x9e, 0xa8, 0xff}
	meshStick  = color.RGBA{0x4c, 0x8d, 0xf6, 0xff}
	meshRouter = color.RGBA{0xf5, 0xa6, 0x23, 0xff}
	meshEnd    = color.RGBA{0xb0, 0xb4, 0xbe, 0xff}
)

// lqiColour runs from red (0) through yellow (60) to green (≥ 120).
func lqiColour(lqi byte, alpha uint8) color.NRGBA {
	t := math.Min(float64(lqi)/120, 1)
	var r, g float64
	if t < 0.5 {
		r, g = 1, t*2
	} else {
		r, g = 1-(t-0.5)*2, 1
	}
	return color.NRGBA{uint8(40 + r*200), uint8(40 + g*180), 60, alpha}
}

type meshLink struct {
	a, b uint16
	lqi  []byte
	tree bool // parent and child
}

func drawMesh(nodes []*meshNode, name func(uint16) string) ([]byte, error) {
	// Who is what, and the links.
	kind := map[uint16]byte{0: 0} // device type
	parent := map[uint16]uint16{}
	links := map[[2]uint16]*meshLink{}
	link := func(a, b uint16) *meshLink {
		k := [2]uint16{min(a, b), max(a, b)}
		l := links[k]
		if l == nil {
			l = &meshLink{a: k[0], b: k[1]}
			links[k] = l
		}
		return l
	}
	for _, n := range nodes {
		if n.short != 0 {
			kind[n.short] = 1
		}
		for _, nb := range n.neighbours {
			if _, ok := kind[nb.short]; !ok || nb.devType < kind[nb.short] {
				kind[nb.short] = nb.devType
			}
			switch nb.relation {
			case 0: // nb is n's parent
				parent[n.short] = nb.short
				l := link(n.short, nb.short)
				l.tree, l.lqi = true, append(l.lqi, nb.lqi)
			case 1: // nb is n's child
				parent[nb.short] = n.short
				l := link(n.short, nb.short)
				l.tree, l.lqi = true, append(l.lqi, nb.lqi)
			case 2: // sibling: routers that hear each other
				l := link(n.short, nb.short)
				l.lqi = append(l.lqi, nb.lqi)
			}
		}
	}

	// Layout.
	cx, cy := float64(meshW)/2, float64(meshH)/2+10
	pos := map[uint16][2]float64{0: {cx, cy}}
	angle := map[uint16]float64{}
	var routers, ends []uint16
	for s, k := range kind {
		switch {
		case s == 0:
		case k == 1:
			routers = append(routers, s)
		default:
			ends = append(ends, s)
		}
	}
	// Routers in tree order, each between its children, so that a router
	// sits next to its parent; routers whose parent we don't know last.
	sort.Slice(routers, func(i, j int) bool { return name(routers[i]) < name(routers[j]) })
	placed := map[uint16]bool{}
	var subtree func(p uint16) []uint16
	subtree = func(p uint16) []uint16 {
		var kids [][]uint16
		for _, s := range routers {
			if pp, ok := parent[s]; ok && pp == p && !placed[s] {
				placed[s] = true
				kids = append(kids, subtree(s))
			}
		}
		var out []uint16
		for i, k := range kids {
			if i == len(kids)/2 && p != 0 {
				out = append(out, p)
			}
			out = append(out, k...)
		}
		if len(kids) == 0 && p != 0 {
			out = append(out, p)
		} else if len(kids) == 1 && p != 0 {
			// one child: the parent first
			out = append([]uint16{p}, kids[0]...)
		}
		return out
	}
	ordered := subtree(0)
	for _, s := range routers {
		if !placed[s] {
			ordered = append(ordered, s)
		}
	}
	routers = ordered
	for i, s := range routers {
		a := 2*math.Pi*float64(i)/float64(len(routers)) - math.Pi/2
		angle[s] = a
		pos[s] = [2]float64{cx + 0.22*meshW*math.Cos(a), cy + 0.25*meshH*math.Sin(a)}
	}
	// End devices: children of a router near it, the stick's in between,
	// then spread evenly in that order.
	pref := map[uint16]float64{}
	var stickKids []uint16
	for _, s := range ends {
		if p, ok := parent[s]; ok && p != 0 {
			pref[s] = angle[p]
		} else {
			stickKids = append(stickKids, s)
		}
	}
	sort.Slice(stickKids, func(i, j int) bool { return name(stickKids[i]) < name(stickKids[j]) })
	for i, s := range stickKids {
		pref[s] = 2*math.Pi*(float64(i)+0.5)/float64(len(stickKids)) - math.Pi/2
	}
	norm := func(a float64) float64 { return math.Mod(a+math.Pi/2+4*math.Pi, 2*math.Pi) }
	sort.Slice(ends, func(i, j int) bool {
		if pi, pj := norm(pref[ends[i]]), norm(pref[ends[j]]); pi != pj {
			return pi < pj
		}
		return name(ends[i]) < name(ends[j])
	})
	for i, s := range ends {
		a := 2*math.Pi*(float64(i)+0.5)/float64(len(ends)) - math.Pi/2
		angle[s] = a
		pos[s] = [2]float64{cx + 0.36*meshW*math.Cos(a), cy + 0.38*meshH*math.Sin(a)}
	}

	img := image.NewRGBA(image.Rect(0, 0, meshW, meshH))
	draw.Draw(img, img.Bounds(), image.NewUniform(meshBG), image.Point{}, draw.Src)
	regular, err := face(goregular.TTF, 19)
	if err != nil {
		return nil, err
	}
	bold, err := face(gobold.TTF, 21)
	if err != nil {
		return nil, err
	}
	small, err := face(gobold.TTF, 15)
	if err != nil {
		return nil, err
	}

	// Links: faint ones first, then the tree.
	var ls []*meshLink
	for _, l := range links {
		if _, ok := pos[l.a]; !ok {
			continue
		}
		if _, ok := pos[l.b]; !ok {
			continue
		}
		ls = append(ls, l)
	}
	sort.Slice(ls, func(i, j int) bool {
		if ls[i].tree != ls[j].tree {
			return !ls[i].tree
		}
		return ls[i].a < ls[j].a || ls[i].a == ls[j].a && ls[i].b < ls[j].b
	})
	type label struct {
		x, y float64
		text string
		c    color.NRGBA
	}
	var labels []label
	for _, l := range ls {
		lqi := l.lqi[0]
		for _, q := range l.lqi {
			lqi = min(lqi, q)
		}
		pa, pb := pos[l.a], pos[l.b]
		w, alpha := 2+5*float64(lqi)/255, uint8(255)
		if !l.tree {
			w, alpha = 1+2*float64(lqi)/255, 110
		}
		c := lqiColour(lqi, alpha)
		line(img, pa, pb, w, c)
		// Labels where there is room: links to end devices further out,
		// between routers off-centre so that crossing ones stay apart.
		t := 0.5
		switch {
		case !l.tree:
			t = 0.4
		case kind[l.a] == 2 || kind[l.b] == 2:
			t = 0.62
			if kind[l.a] == 2 {
				t = 0.38
			}
		}
		labels = append(labels, label{pa[0] + (pb[0]-pa[0])*t, pa[1] + (pb[1]-pa[1])*t, fmt.Sprint(lqi), lqiColour(lqi, 255)})
	}
	for _, lb := range labels {
		wd := float64(font.MeasureString(small, lb.text).Ceil())
		disc(img, lb.x, lb.y, wd/2+7, meshBG)
		text(img, small, lb.x-wd/2, lb.y+5, lb.text, lb.c)
	}

	// Nodes and names.
	for s, p := range pos {
		r, c := 9.0, meshEnd
		switch {
		case s == 0:
			r, c = 22, meshStick
		case kind[s] == 1:
			r, c = 14, meshRouter
		}
		disc(img, p[0], p[1], r+3, meshBG)
		disc(img, p[0], p[1], r, c)
		f := regular
		if s == 0 || kind[s] == 1 {
			f = bold
		}
		n := name(s)
		wd := float64(font.MeasureString(f, n).Ceil())
		x, y := p[0]-wd/2, p[1]+r+24
		if s != 0 && kind[s] != 1 { // outer ring: the name outward
			a := angle[s]
			ca, sa := math.Cos(a), math.Sin(a)
			x = p[0] + ca*(r+8) - wd*(1-ca)/2
			y = p[1] + sa*(r+18) + 7
		}
		x = math.Max(8, math.Min(x, meshW-wd-8))
		text(img, f, x, y, n, meshText)
	}

	// Legend.
	text(img, bold, 20, 34, "Zigbee mesh", meshText)
	text(img, regular, 20, 60, "link quality (LQI, 0–255): colour and thickness; faint lines: routers that hear each other", meshDim)
	lx := 20.0
	for _, q := range []byte{10, 40, 70, 100, 150, 220} {
		line(img, [2]float64{lx, 86}, [2]float64{lx + 40, 86}, 2+5*float64(q)/255, lqiColour(q, 255))
		text(img, regular, lx+46, 93, fmt.Sprint(q), meshDim)
		lx += 100
	}
	legend := []struct {
		c    color.RGBA
		r    float64
		text string
	}{{meshStick, 11, "stick"}, {meshRouter, 9, "router (switch)"}, {meshEnd, 7, "end device (knob, sensor)"}}
	lx = 20
	for _, e := range legend {
		disc(img, lx+11, meshH-28, e.r, e.c)
		text(img, regular, lx+28, meshH-21, e.text, meshDim)
		lx += 40 + float64(font.MeasureString(regular, e.text).Ceil())
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func face(ttf []byte, size float64) (font.Face, error) {
	f, err := opentype.Parse(ttf)
	if err != nil {
		return nil, err
	}
	return opentype.NewFace(f, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingFull})
}

func fill(img *image.RGBA, z *vector.Rasterizer, c color.Color) {
	z.Draw(img, img.Bounds(), image.NewUniform(c), image.Point{})
}

func line(img *image.RGBA, a, b [2]float64, w float64, c color.Color) {
	dx, dy := b[0]-a[0], b[1]-a[1]
	l := math.Hypot(dx, dy)
	if l == 0 {
		return
	}
	nx, ny := -dy/l*w/2, dx/l*w/2
	z := vector.NewRasterizer(meshW, meshH)
	z.MoveTo(float32(a[0]+nx), float32(a[1]+ny))
	z.LineTo(float32(b[0]+nx), float32(b[1]+ny))
	z.LineTo(float32(b[0]-nx), float32(b[1]-ny))
	z.LineTo(float32(a[0]-nx), float32(a[1]-ny))
	z.ClosePath()
	fill(img, z, c)
}

func disc(img *image.RGBA, x, y, r float64, c color.Color) {
	z := vector.NewRasterizer(meshW, meshH)
	const n = 48
	for i := 0; i <= n; i++ {
		a := 2 * math.Pi * float64(i) / n
		px, py := float32(x+r*math.Cos(a)), float32(y+r*math.Sin(a))
		if i == 0 {
			z.MoveTo(px, py)
		} else {
			z.LineTo(px, py)
		}
	}
	z.ClosePath()
	fill(img, z, c)
}

func text(img *image.RGBA, f font.Face, x, y float64, s string, c color.Color) {
	d := font.Drawer{Dst: img, Src: image.NewUniform(c), Face: f, Dot: fixed.P(int(x), int(y))}
	d.DrawString(s)
}

// kittyImage shows a PNG inline with the kitty graphics protocol, in
// chunks of 4096 base64 bytes.
func kittyImage(w io.Writer, png []byte) error {
	enc := base64.StdEncoding.EncodeToString(png)
	for i := 0; i < len(enc); i += 4096 {
		chunk := enc[i:min(i+4096, len(enc))]
		more := 0
		if i+4096 < len(enc) {
			more = 1
		}
		var err error
		if i == 0 {
			_, err = fmt.Fprintf(w, "\x1b_Ga=T,f=100,q=2,m=%d;%s\x1b\\", more, chunk)
		} else {
			_, err = fmt.Fprintf(w, "\x1b_Gm=%d;%s\x1b\\", more, chunk)
		}
		if err != nil {
			return err
		}
	}
	_, err := fmt.Fprintln(w)
	return err
}
