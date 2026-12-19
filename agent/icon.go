package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
)

// kiteIcon draws the tray icon (a kite: diamond with a cross and tail) and returns it as PNG and ICO bytes.
func kiteIcon(size int) (pngBytes, icoBytes []byte) {
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	s := float64(size)
	cx, top, mid, bot, half := s*0.5, s*0.06, s*0.38, s*0.78, s*0.34
	fill := color.RGBA{0x38, 0xbd, 0xf8, 0xff}
	dark := color.RGBA{0x0c, 0x4a, 0x6e, 0xff}
	tail := color.RGBA{0xf5, 0x9e, 0x0b, 0xff}
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			fx, fy := float64(x)+0.5, float64(y)+0.5
			var w float64
			if fy >= top && fy <= mid {
				w = half * (fy - top) / (mid - top)
			} else if fy > mid && fy <= bot {
				w = half * (bot - fy) / (bot - mid)
			} else {
				continue
			}
			if math.Abs(fx-cx) <= w {
				c := fill
				if math.Abs(fx-cx) < s*0.035 || math.Abs(fy-mid) < s*0.035 {
					c = dark
				}
				img.Set(x, y, c)
			}
		}
	}
	for y := int(bot); y < size; y++ { // wavy tail
		x := int(cx + math.Sin(float64(y)/s*14)*s*0.07)
		for dx := -int(s*0.03) - 1; dx <= int(s*0.03); dx++ {
			img.Set(x+dx, y, tail)
		}
	}
	var pb bytes.Buffer
	png.Encode(&pb, img)
	var ib bytes.Buffer
	binary.Write(&ib, binary.LittleEndian, []uint16{0, 1, 1})
	ib.Write([]byte{byte(size % 256), byte(size % 256), 0, 0})
	binary.Write(&ib, binary.LittleEndian, []uint16{1, 32})
	binary.Write(&ib, binary.LittleEndian, []uint32{uint32(pb.Len()), 22})
	ib.Write(pb.Bytes())
	return pb.Bytes(), ib.Bytes()
}
