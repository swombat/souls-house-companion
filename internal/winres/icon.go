package winres

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
)

// Mark selects the house-mark visual state (matches cmd/tray/icon.go).
type Mark int

const (
	MarkRunning Mark = iota
	MarkPaused
	MarkDisconnected
)

var (
	houseCoral  = color.NRGBA{0xf1, 0x5d, 0x61, 0xff}
	roofColour  = color.NRGBA{0x2b, 0x2b, 0x2b, 0xff}
	roofLight   = color.NRGBA{0xe8, 0xe6, 0xe3, 0xff}
	unknownGrey = color.NRGBA{0x8a, 0x8a, 0x8a, 0xff}
)

// RenderMarkPNG renders the souls.house house mark into a square PNG at size px.
// lightRoof uses a light roof chevron (good on dark taskbars); darkRoof uses a
// dark chevron with a soft backdrop for light/Explorer contexts.
func RenderMarkPNG(m Mark, size int, lightRoof bool) []byte {
	const ss = 4
	scale := float64(size) * 0.92 / 240.0
	offX := (float64(size) - 240*scale) / 2
	offY := (float64(size) - 210*scale) / 2
	pt := func(x, y float64) (float64, float64) { return offX + x*scale, offY + y*scale }

	ax, ay := pt(16, 100)
	bx, by := pt(120, 24)
	cx, cy := pt(224, 100)
	roofHalf := 26 * scale / 2
	ox, oy := pt(120, 148)
	orbR := 58 * scale
	ringW := 22 * scale
	roof := roofColour
	if lightRoof {
		roof = roofLight
	}

	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			var r, g, b, a float64
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					x := float64(px) + (float64(sx)+0.5)/ss
					y := float64(py) + (float64(sy)+0.5)/ss
					c, ok := sampleMark(m, roof, x, y, ax, ay, bx, by, cx, cy, roofHalf, ox, oy, orbR, ringW)
					if !ok {
						continue
					}
					r += float64(c.R)
					g += float64(c.G)
					b += float64(c.B)
					a += 255
				}
			}
			if a == 0 {
				continue
			}
			n := float64(ss * ss)
			covered := a / 255
			img.SetNRGBA(px, py, color.NRGBA{
				R: uint8(r / covered),
				G: uint8(g / covered),
				B: uint8(b / covered),
				A: uint8(a / n),
			})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func sampleMark(m Mark, roof color.NRGBA, x, y, ax, ay, bx, by, cx, cy, roofHalf, ox, oy, orbR, ringW float64) (color.NRGBA, bool) {
	if segDist(x, y, ax, ay, bx, by) <= roofHalf || segDist(x, y, bx, by, cx, cy) <= roofHalf {
		return roof, true
	}
	d := math.Hypot(x-ox, y-oy)
	switch m {
	case MarkRunning:
		if d <= orbR {
			return houseCoral, true
		}
	default:
		mid := orbR - ringW/2
		if math.Abs(d-mid) <= ringW/2 {
			if m == MarkPaused {
				return houseCoral, true
			}
			return unknownGrey, true
		}
	}
	return color.NRGBA{}, false
}

func segDist(px, py, ax, ay, bx, by float64) float64 {
	dx, dy := bx-ax, by-ay
	l2 := dx*dx + dy*dy
	if l2 == 0 {
		return math.Hypot(px-ax, py-ay)
	}
	t := ((px-ax)*dx + (py-ay)*dy) / l2
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	return math.Hypot(px-(ax+t*dx), py-(ay+t*dy))
}

// RenderMarkICO packs multi-resolution PNG-in-ICO bytes (16, 32, 48, 256 px)
// suitable for Windows executables, Start Menu shortcuts, and system tray icons.
func RenderMarkICO(m Mark, lightRoof bool) []byte {
	sizes := []int{16, 32, 48, 256}
	pngs := make([][]byte, len(sizes))
	for i, sz := range sizes {
		pngs[i] = RenderMarkPNG(m, sz, lightRoof)
	}
	return packICO(sizes, pngs)
}

func packICO(sizes []int, images [][]byte) []byte {
	var out bytes.Buffer
	// ICONDIR header (6 bytes)
	_ = binary.Write(&out, binary.LittleEndian, uint16(0))           // reserved
	_ = binary.Write(&out, binary.LittleEndian, uint16(1))           // type = 1 (ICO)
	_ = binary.Write(&out, binary.LittleEndian, uint16(len(images))) // count

	offset := uint32(6 + 16*len(images))
	for i, sz := range sizes {
		w := uint8(sz)
		h := uint8(sz)
		if sz >= 256 {
			w, h = 0, 0
		}
		out.WriteByte(w)
		out.WriteByte(h)
		out.WriteByte(0)                                        // color count
		out.WriteByte(0)                                        // reserved
		_ = binary.Write(&out, binary.LittleEndian, uint16(1))  // color planes
		_ = binary.Write(&out, binary.LittleEndian, uint16(32)) // bits per pixel
		_ = binary.Write(&out, binary.LittleEndian, uint32(len(images[i])))
		_ = binary.Write(&out, binary.LittleEndian, offset)
		offset += uint32(len(images[i]))
	}
	for _, img := range images {
		out.Write(img)
	}
	return out.Bytes()
}
