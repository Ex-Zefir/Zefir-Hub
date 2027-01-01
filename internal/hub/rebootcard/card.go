// Package rebootcard renders a self-contained Telegram status photo.
package rebootcard

import (
	"archive/zip"
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"math"
	"strings"
	"sync"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/gobolditalic"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/webp"
)

// Flagpedia, public domain country flags, https://flagcdn.com/w80.zip
//
//go:embed flags.zip
var flags []byte

type Row struct{ Name, State, Label string }
type Card struct {
	Group   string
	Rows    []Row
	Elapsed int64
	Done    bool
	Detail  string
}

const width = 960

type canvas struct {
	*image.RGBA
	faces map[int]font.Face
}
type assets struct {
	logo         image.Image
	poses        [4]image.Image
	flags        map[string]*zip.File
	bold, italic *opentype.Font
}

var loadOnce sync.Once
var art assets
var loadErr error

func initArt(logo, mascot []byte) error {
	l, e := webp.Decode(bytes.NewReader(logo))
	if e != nil {
		return e
	}
	art.logo = scale(l, 260, int(260*l.Bounds().Dy()/l.Bounds().Dx()))
	m, e := jpeg.Decode(bytes.NewReader(mascot))
	if e != nil {
		return e
	}
	size := m.Bounds().Dx() / 2
	for i := range art.poses {
		origin := image.Pt(i%2*size, i/2*size)
		src := m.(interface {
			SubImage(image.Rectangle) image.Image
		}).SubImage(image.Rect(0, 0, size, size).Add(origin))
		pic := scale(src, 416, 416)
		mask := image.NewAlpha(pic.Bounds())
		for y := 0; y < 416; y++ {
			for x := 0; x < 416; x++ {
				d := math.Hypot(float64(x-208)/213, float64(y-208)/235)
				opacity := min(1.0, max(0.0, (.96-d)*3.3)) * min(1.0, max(0.0, float64(352-y)/72))
				mask.SetAlpha(x, y, color.Alpha{uint8(255 * opacity)})
			}
		}
		dst := image.NewRGBA(pic.Bounds())
		draw.DrawMask(dst, dst.Bounds(), pic, image.Point{}, mask, image.Point{}, draw.Src)
		art.poses[i] = dst
	}
	z, e := zip.NewReader(bytes.NewReader(flags), int64(len(flags)))
	if e != nil {
		return e
	}
	art.flags = map[string]*zip.File{}
	for _, f := range z.File {
		art.flags[f.Name] = f
	}
	art.bold, e = opentype.Parse(gobold.TTF)
	if e != nil {
		return e
	}
	art.italic, e = opentype.Parse(gobolditalic.TTF)
	return e
}
func scale(src image.Image, w, h int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Src, nil)
	return dst
}
func rgb(hex int) color.RGBA { return color.RGBA{byte(hex >> 16), byte(hex >> 8), byte(hex), 255} }
func mix(a, b color.RGBA, t float64) color.RGBA {
	blend := func(x, y uint8) uint8 { return uint8(float64(x)*(1-t) + float64(y)*t + .5) }
	return color.RGBA{blend(a.R, b.R), blend(a.G, b.G), blend(a.B, b.B), 255}
}

var white = rgb(0xf3fbff)
var dim = rgb(0xa6bad0)
var mint = rgb(0x61f5da)
var green = rgb(0x67f2ae)
var red = rgb(0xff788e)

func (c *canvas) box(x, y, w, h, r int, col color.RGBA) {
	if w <= 0 || h <= 0 {
		return
	}
	ink := image.NewUniform(col)
	r = min(r, h/2, w/2)
	for j := 0; j < h; j++ {
		inset := 0
		if k := min(j, h-j-1); k < r {
			d := float64(r-k) - .5
			inset = int(float64(r) - math.Sqrt(float64(r*r)-d*d) + .5)
		}
		draw.Draw(c.RGBA, image.Rect(x+inset, y+j, x+w-inset, y+j+1), ink, image.Point{}, draw.Src)
	}
}
func (c *canvas) face(size int) font.Face {
	if f := c.faces[size]; f != nil {
		return f
	}
	ft := art.bold
	n := size
	if n < 0 {
		ft = art.italic
		n = -n
	}
	f, _ := opentype.NewFace(ft, &opentype.FaceOptions{Size: float64(n), DPI: 72, Hinting: font.HintingFull})
	c.faces[size] = f
	return f
}
func (c *canvas) text(x, y, size int, s string, col color.RGBA) {
	d := font.Drawer{Dst: c.RGBA, Src: image.NewUniform(col), Face: c.face(size), Dot: fixed.P(x, y)}
	d.DrawString(s)
}
func (c *canvas) measure(n int, s string) int { return font.MeasureString(c.face(n), s).Ceil() }
func (c *canvas) right(x, y, n int, s string, col color.RGBA) {
	c.text(x-c.measure(n, s), y, n, s, col)
}
func (c *canvas) paste(src image.Image, x, y int) {
	draw.Draw(c.RGBA, src.Bounds().Add(image.Pt(x, y)), src, src.Bounds().Min, draw.Over)
}
func splitFlag(name string) (string, string) {
	r := []rune(name)
	for i := 1; i < len(r); i++ {
		a, b := r[i-1]-0x1f1e6, r[i]-0x1f1e6
		if a >= 0 && a < 26 && b >= 0 && b < 26 {
			return string([]rune{'a' + a, 'a' + b}), strings.TrimSpace(string(r[:i-1]) + string(r[i+1:]))
		}
	}
	return "", name
}
func (c *canvas) flag(code string, x, y int) bool {
	f := art.flags[code+".png"]
	if f == nil {
		return false
	}
	in, err := f.Open()
	if err != nil {
		return false
	}
	defer in.Close()
	img, err := png.Decode(in)
	if err != nil {
		return false
	}
	pic := scale(img, 64, 44)
	for i := 0; i < 8; i++ {
		for j := 0; j < 8; j++ {
			if (8-i)*(8-i)+(8-j)*(8-j) > 64 {
				for _, a := range []int{i, 63 - i} {
					for _, b := range []int{j, 43 - j} {
						pic.SetRGBA(a, b, color.RGBA{})
					}
				}
			}
		}
	}
	c.paste(pic, x, y-22)
	return true
}
func (c *canvas) back(accent color.RGBA) {
	h := c.Bounds().Dy()
	for y := 0; y < h; y++ {
		for x := 0; x < width; x++ {
			a := float64(x) / width
			b := float64(y) / float64(h)
			glow := max(0., 1-a*a*2-b*b*4)
			col := mix(rgb(0x09121e), accent, .23*glow*glow)
			pink := max(0., 1-(1-a)*(1-a)*3-(1-b)*(1-b)*3)
			c.SetRGBA(x, y, mix(col, rgb(0xf776ae), .14*pink*pink))
		}
	}
	for j := 0; j < 24; j++ {
		for x := 0; x < width; x++ {
			y := int(257+38*math.Sin(float64(x)/145+float64(j)*.04)) + j*2
			c.SetRGBA(x, y, mix(c.RGBAAt(x, y), accent, .13))
		}
	}
	for i := 0; i < 42; i++ {
		x, y := (i*167+38)%width, (i*193+69)%311
		c.box(x, y, 3, 3, 1, mix(c.RGBAAt(x, y), accent, .4))
	}
}
func (c *canvas) indicator(x, y int, col color.RGBA, t int64) {
	for i := 0; i < 12; i++ {
		theta := float64(i) * math.Pi / 6
		k := float64((int(t/4) - i + 120) % 12)
		ink := mix(col, rgb(0x172b38), k/14)
		c.box(x+int(16*math.Cos(theta))-3, y+int(16*math.Sin(theta))-3, 7, 7, 3, ink)
	}
}
func (c *canvas) wrap(s string, n, w int) []string {
	var lines []string
	line := ""
	for _, r := range s {
		if r == 0xfe0f || r == 0x200d {
			continue
		}
		if _, ok := c.face(n).GlyphAdvance(r); !ok {
			continue
		}
		if c.measure(n, line+string(r)) > w {
			if i := strings.LastIndexByte(line, ' '); i > 0 && r != ' ' {
				lines = append(lines, line[:i])
				line = line[i+1:]
			} else {
				lines = append(lines, line)
				line = ""
			}
		}
		if line == "" && r == ' ' {
			continue
		}
		line += string(r)
	}
	if line != "" {
		lines = append(lines, line)
	}
	return lines
}

type rowView struct {
	Row
	code    string
	lines   []string
	size, h int
}

func Render(card Card, logo, mascot []byte) ([]byte, error) {
	loadOnce.Do(func() { loadErr = initArt(logo, mascot) })
	if loadErr != nil {
		return nil, loadErr
	}
	if len(card.Rows) == 0 || len(card.Rows) > 20 {
		return nil, errors.New("invalid number of VPS")
	}
	c := canvas{faces: map[int]font.Face{}}
	defer func() {
		for _, f := range c.faces {
			f.Close()
		}
	}()
	rows := make([]rowView, 0, len(card.Rows))
	ok, fail, skip, paused := 0, 0, 0, 0
	height := 0
	for _, row := range card.Rows {
		code, name := splitFlag(row.Name)
		size := 43
		if c.measure(size, name) > 474 {
			size = 34
		}
		lines := c.wrap(name, size, 474)
		if len(lines) == 0 {
			return nil, errors.New("use text for unsupported name")
		}
		h := 104 + (len(lines)-1)*42
		height += h
		rows = append(rows, rowView{row, code, lines, size, h})
		switch row.State {
		case "ok":
			ok++
		case "failed":
			fail++
		case "cooldown":
			paused++
		case "skipped":
			skip++
		}
	}
	total := len(rows)
	title, accent, pose := "Перезагрузка", mint, 1
	if card.Done {
		if ok == total {
			title, accent, pose = "Все в сети", green, 2
			if total == 1 {
				title = "Сервер в сети"
			}
		} else if paused > 0 && paused+ok == total {
			title, accent, pose = "Есть пропуски", rgb(0xffcb74), 0
			if paused == total {
				title = "Пропущено"
			}
		} else {
			title, accent, pose = "Есть ошибки", red, 3
		}
	} else if fail > 0 {
		accent = red
	}
	group := card.Group
	if group == "" {
		group = "VPS"
	}
	_, group = splitFlag(group)
	heading := c.wrap(group, 42, 540)
	if len(heading) == 0 || len(heading) > 2 {
		return nil, errors.New("use text for long title")
	}
	detail := c.wrap(card.Detail, 32, 830)
	height += 535 + len(detail)*43
	if height > 3150 {
		return nil, errors.New("use text for long list")
	}
	c.RGBA = image.NewRGBA(image.Rect(0, 0, width, height))
	c.back(accent)
	c.paste(art.poses[pose], 546, -12)
	c.paste(art.logo, 48, 38)
	c.text(307, 104, -24, "HUB", mint)
	c.text(48, 192, 70, title, white)
	for i, line := range heading {
		c.text(52, 255+i*47, 42, line, accent)
	}
	c.box(34, 324, 892, height-360, 38, mix(rgb(0x24364a), accent, .23))
	c.box(36, 326, 888, height-364, 36, rgb(0x12202f))
	summary := fmt.Sprintf("В сети   %d / %d", ok, total)
	if fail+skip > 0 {
		summary = fmt.Sprintf("В сети %d   ·   Ошибок %d", ok, fail)
	}
	if paused > 0 && fail+skip == 0 {
		summary = fmt.Sprintf("В сети %d   ·   Пропущено %d", ok, paused)
	}
	if total == 1 && paused == 0 {
		summary = "Прошло времени"
		if card.Done {
			summary = "Время операции"
		}
	}
	c.text(72, 393, 38, summary, white)
	t := max(int64(0), card.Elapsed)
	stamp := fmt.Sprintf("%02d:%02d", t/60, t%60)
	c.right(887, 393, 40, stamp, accent)
	c.box(72, 425, 816, 15, 8, rgb(0x304355))
	filled := 816 * ok / total
	if total == 1 && !card.Done {
		c.box(72+int((t/4)%9)*82, 425, 160, 15, 8, accent)
	} else if fail+paused > 0 {
		for i, row := range rows {
			col := rgb(0x304355)
			switch row.State {
			case "ok":
				col = green
			case "cooldown":
				col = rgb(0xffcb74)
			case "failed":
				col = red
			default:
				continue
			}
			x := 816 * i / total
			c.box(72+x, 425, 816*(i+1)/total-x, 15, 8, col)
		}
	} else if filled > 0 {
		c.box(72, 425, filled, 15, 8, accent)
	}
	y := 465
	for i, row := range rows {
		mid := y + row.h/2
		if i > 0 {
			c.box(72, y, 816, 2, 0, rgb(0x263646))
		}
		col, label := dim, "В очереди"
		switch row.State {
		case "running":
			col, label = mint, "Перезапуск"
		case "ok":
			col, label = green, "В сети"
		case "failed":
			col, label = red, "Ошибка"
		case "cooldown":
			col, label = rgb(0xffcb74), "Пауза 5 мин"
		case "skipped":
			label = "Пропуск"
		}
		if row.Label != "" {
			label = row.Label
		}
		if row.State == "running" || row.State == "failed" {
			c.box(52, y+5, 856, row.h-10, 23, mix(rgb(0x12202f), col, .095))
		}
		if !c.flag(row.code, 76, mid) {
			c.box(76, mid-23, 64, 46, 12, rgb(0x263c51))
			c.text(90, mid+11, 30, fmt.Sprintf("%02d", i+1), dim)
		}
		for k, line := range row.lines {
			c.text(165, mid+row.size/3+(2*k-len(row.lines)+1)*21, row.size, line, white)
		}
		n := 32
		if c.measure(n, label) > 218 {
			n = 27
		}
		c.right(888, mid+n/3, n, label, col)
		cx := 862 - c.measure(n, label)
		if row.State == "running" {
			c.indicator(cx, mid, col, t)
		} else {
			c.box(cx-15, mid-15, 30, 30, 15, mix(rgb(0x12202f), col, .22))
			c.box(cx-8, mid-8, 16, 16, 8, col)
		}
		y += row.h
	}
	for i, line := range detail {
		c.text(72, y+31+i*43, 32, line, red)
	}
	var buf bytes.Buffer
	err := jpeg.Encode(&buf, c.RGBA, &jpeg.Options{Quality: 88})
	return buf.Bytes(), err
}
