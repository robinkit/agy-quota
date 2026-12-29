package server

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
	"sync"
)

type rgbFloat struct {
	r, g, b float64
}

type icoFrame struct {
	size int
	data []byte
}

var (
	faviconIcoOnce     sync.Once
	faviconIcoBytes    []byte
	appleTouchIconOnce sync.Once
	appleTouchIconPNG  []byte

	auroraLeftEndRad  = math.Atan2(51.2-32.0, 26.5-32.0)
	auroraRightEndRad = math.Atan2(51.2-32.0, 37.5-32.0)
)

// getFaviconICO 返回内存生成的 16x16 + 32x32 多分辨率 PNG-in-ICO 图标字节。
func getFaviconICO() []byte {
	faviconIcoOnce.Do(func() {
		png16 := renderAuroraIconPNG(16, 4)
		png32 := renderAuroraIconPNG(32, 4)
		faviconIcoBytes = packPNGsAsICO([]icoFrame{
			{size: 16, data: png16},
			{size: 32, data: png32},
		})
	})
	return faviconIcoBytes
}

// getAppleTouchIconPNG 返回内存生成的 180x180 透明底抗锯齿 PNG 图标字节。
func getAppleTouchIconPNG() []byte {
	appleTouchIconOnce.Do(func() {
		appleTouchIconPNG = renderAuroraIconPNG(180, 4)
	})
	return appleTouchIconPNG
}

func linGrad(x, y, x1, y1, x2, y2 float64, c1, c2 rgbFloat) rgbFloat {
	dx, dy := x2-x1, y2-y1
	t := ((x-x1)*dx + (y-y1)*dy) / (dx*dx + dy*dy)
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	return rgbFloat{
		r: c1.r + (c2.r-c1.r)*t,
		g: c1.g + (c2.g-c1.g)*t,
		b: c1.b + (c2.b-c1.b)*t,
	}
}

func sampleAuroraIcon(x, y float64) (rgbFloat, bool) {
	// 1. Rounded rect background & border: rect x=2 y=2 w=60 h=60 rx=15, stroke-width=2.2
	qx := math.Abs(x-32.0) - 15.0
	qy := math.Abs(y-32.0) - 15.0
	sd := math.Hypot(math.Max(qx, 0), math.Max(qy, 0)) + math.Min(math.Max(qx, qy), 0) - 15.0
	if sd > 1.1 {
		return rgbFloat{}, false
	}
	var col rgbFloat
	if sd >= -1.1 {
		col = rgbFloat{0x31, 0x3B, 0x52}
	} else {
		col = linGrad(x, y, 8, 6, 56, 58, rgbFloat{0x13, 0x1B, 0x2E}, rgbFloat{0x08, 0x0B, 0x13})
	}

	// 2. Recessed track circle: r=20, stroke-width=6.5 (half=3.25)
	dx, dy := x-32.0, y-32.0
	dist := math.Hypot(dx, dy)
	if math.Abs(dist-20.0) <= 3.25 {
		col = rgbFloat{0x1E, 0x25, 0x38}
	}

	// 3. Left Gemini arc (round cap, half=3.4)
	ang := math.Atan2(dy, dx)
	var dLeft float64
	if math.Abs(ang) >= auroraLeftEndRad {
		dLeft = math.Abs(dist - 20.0)
	} else {
		dLeft = math.Min(math.Hypot(x-26.5, y-12.8), math.Hypot(x-26.5, y-51.2))
	}
	if dLeft <= 3.4 {
		col = linGrad(x, y, 12, 12, 26, 52, rgbFloat{0x38, 0xBD, 0xF8}, rgbFloat{0x2D, 0xD4, 0xBF})
	}

	// 4. Right Claude/GPT arc (round cap, half=3.4)
	var dRight float64
	if math.Abs(ang) <= auroraRightEndRad {
		dRight = math.Abs(dist - 20.0)
	} else {
		dRight = math.Min(math.Hypot(x-37.5, y-12.8), math.Hypot(x-37.5, y-51.2))
	}
	if dRight <= 3.4 {
		col = linGrad(x, y, 38, 12, 52, 52, rgbFloat{0xFB, 0xBF, 0x24}, rgbFloat{0xFB, 0x92, 0x3C})
	}

	// 5. Center 4-point quadratic Bezier star (#F8FAFC)
	u, v := math.Abs(dx), math.Abs(dy)
	if u <= 11.5 && v <= 11.5 {
		t := (-2.4 + math.Sqrt(5.76+36.4*u)) / 18.2
		yCurve := (1.0-t)*(1.0-t)*11.5 + 2.4*(1.0-t)*t
		if v <= yCurve {
			col = rgbFloat{0xF8, 0xFA, 0xFC}
		}
	}

	return col, true
}

func clampByte(v float64) uint8 {
	r := math.Round(v)
	if r < 0 {
		return 0
	}
	if r > 255 {
		return 255
	}
	return uint8(r)
}

func renderAuroraIconPNG(size, ss int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	total := float64(ss * ss)
	scale := 64.0 / float64(size)
	invSS := 1.0 / float64(ss)

	for iy := 0; iy < size; iy++ {
		for ix := 0; ix < size; ix++ {
			var sr, sg, sb float64
			var hits int
			for sy := 0; sy < ss; sy++ {
				y := (float64(iy) + (float64(sy)+0.5)*invSS) * scale
				for sx := 0; sx < ss; sx++ {
					x := (float64(ix) + (float64(sx)+0.5)*invSS) * scale
					if c, ok := sampleAuroraIcon(x, y); ok {
						sr += c.r
						sg += c.g
						sb += c.b
						hits++
					}
				}
			}
			if hits == 0 {
				continue
			}
			hf := float64(hits)
			img.SetNRGBA(ix, iy, color.NRGBA{
				R: clampByte(sr / hf),
				G: clampByte(sg / hf),
				B: clampByte(sb / hf),
				A: clampByte(255.0 * hf / total),
			})
		}
	}

	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	_ = enc.Encode(&buf, img)
	return buf.Bytes()
}

func packPNGsAsICO(frames []icoFrame) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(len(frames)))

	offset := uint32(6 + 16*len(frames))
	for _, f := range frames {
		dim := uint8(f.size)
		if f.size >= 256 {
			dim = 0
		}
		buf.WriteByte(dim)
		buf.WriteByte(dim)
		buf.WriteByte(0)
		buf.WriteByte(0)
		_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
		_ = binary.Write(&buf, binary.LittleEndian, uint16(32))
		_ = binary.Write(&buf, binary.LittleEndian, uint32(len(f.data)))
		_ = binary.Write(&buf, binary.LittleEndian, offset)
		offset += uint32(len(f.data))
	}
	for _, f := range frames {
		buf.Write(f.data)
	}
	return buf.Bytes()
}
