package hyperv

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
)

// ThumbnailToPNG converts a Hyper-V RGB565 frame to PNG.
func ThumbnailToPNG(t Thumbnail) ([]byte, error) {
	img := image.NewNRGBA(image.Rect(0, 0, t.Width, t.Height))
	for i := 0; i < t.Width*t.Height; i++ {
		px := uint16(t.Data[i*2]) | uint16(t.Data[i*2+1])<<8
		r, g, b := uint8(px>>11&0x1f), uint8(px>>5&0x3f), uint8(px&0x1f)
		// Replicate the high bits into the low ones so white stays white.
		img.SetNRGBA(i%t.Width, i/t.Width, color.NRGBA{R: r<<3 | r>>2, G: g<<2 | g>>4, B: b<<3 | b>>2, A: 255})
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
