package server

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/png"
	"testing"

	"github.com/agy-quota/agy-quota/web"
)

func TestGeneratedFaviconAndNoBinaryStaticAssets(t *testing.T) {
	// 1. Ensure binary icon files are NOT embedded in web/static (prevents Orca marketplace binary-files rejection)
	for _, forbidden := range []string{"static/favicon.ico", "static/apple-touch-icon.png"} {
		if _, err := web.StaticFiles.ReadFile(forbidden); err == nil {
			t.Fatalf("binary asset %s must not be checked into web/static", forbidden)
		}
	}

	// 2. Verify generated 180x180 PNG decodes cleanly and matches Aurora Dual-Ring geometry
	rawPNG := getAppleTouchIconPNG()
	img, err := png.Decode(bytes.NewReader(rawPNG))
	if err != nil {
		t.Fatalf("png.Decode apple-touch-icon: %v", err)
	}
	b := img.Bounds()
	if b.Dx() != 180 || b.Dy() != 180 {
		t.Fatalf("expected 180x180 apple-touch-icon, got %dx%d", b.Dx(), b.Dy())
	}
	nrgba, ok := img.(*image.NRGBA)
	if !ok {
		t.Fatalf("expected *image.NRGBA, got %T", img)
	}
	// Corner must be transparent
	if c := nrgba.NRGBAAt(0, 0); c.A != 0 {
		t.Fatalf("expected transparent corner at (0,0), got %+v", c)
	}
	// Center star must be bright white (#F8FAFC)
	if c := nrgba.NRGBAAt(90, 90); c.R < 240 || c.G < 240 || c.B < 240 || c.A != 255 {
		t.Fatalf("expected bright white star center at (90,90), got %+v", c)
	}
	// Left arc (Gemini cyan/teal)
	if c := nrgba.NRGBAAt(34, 90); c.R > 100 || c.G < 180 || c.B < 180 || c.A != 255 {
		t.Fatalf("expected Gemini cyan/teal left arc at (34,90), got %+v", c)
	}
	// Right arc (Claude/GPT amber/orange)
	if c := nrgba.NRGBAAt(146, 90); c.R < 230 || c.G < 130 || c.B > 100 || c.A != 255 {
		t.Fatalf("expected Claude amber/orange right arc at (146,90), got %+v", c)
	}

	// 3. Verify generated ICO contains valid 16x16 and 32x32 PNG frames
	rawICO := getFaviconICO()
	if len(rawICO) < 6+32 {
		t.Fatalf("ICO too short: %d", len(rawICO))
	}
	if binary.LittleEndian.Uint16(rawICO[0:2]) != 0 || binary.LittleEndian.Uint16(rawICO[2:4]) != 1 {
		t.Fatalf("invalid ICO header: %x", rawICO[0:6])
	}
	count := int(binary.LittleEndian.Uint16(rawICO[4:6]))
	if count != 2 {
		t.Fatalf("expected 2 ICO frames (16 & 32), got %d", count)
	}
	wantSizes := []int{16, 32}
	for i, want := range wantSizes {
		ent := rawICO[6+i*16 : 6+(i+1)*16]
		if int(ent[0]) != want || int(ent[1]) != want {
			t.Fatalf("frame %d expected %dx%d, got %dx%d", i, want, want, ent[0], ent[1])
		}
		frameLen := binary.LittleEndian.Uint32(ent[8:12])
		frameOff := binary.LittleEndian.Uint32(ent[12:16])
		if int(frameOff+frameLen) > len(rawICO) {
			t.Fatalf("frame %d out of bounds: off=%d len=%d total=%d", i, frameOff, frameLen, len(rawICO))
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(rawICO[frameOff : frameOff+frameLen]))
		if err != nil {
			t.Fatalf("frame %d PNG DecodeConfig: %v", i, err)
		}
		if cfg.Width != want || cfg.Height != want {
			t.Fatalf("frame %d PNG dimensions %dx%d, want %dx%d", i, cfg.Width, cfg.Height, want, want)
		}
	}
}
