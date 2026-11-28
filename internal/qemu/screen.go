package qemu

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
)

// PPMToPNG converts a binary PPM (P6), the format QEMU's screendump writes,
// into a PNG.
func PPMToPNG(r io.Reader) ([]byte, error) {
	br := bufio.NewReader(r)
	var magic string
	var w, h, maxval int
	if err := scanTokens(br, &magic, &w, &h, &maxval); err != nil {
		return nil, fmt.Errorf("read ppm header: %w", err)
	}
	if magic != "P6" || maxval != 255 || w <= 0 || h <= 0 || w > 16384 || h > 16384 {
		return nil, fmt.Errorf("unsupported ppm: %s %dx%d max %d", magic, w, h, maxval)
	}
	pix := make([]byte, w*h*3)
	if _, err := io.ReadFull(br, pix); err != nil {
		return nil, fmt.Errorf("read ppm pixels: %w", err)
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < w*h; i++ {
		img.SetNRGBA(i%w, i/w, color.NRGBA{R: pix[i*3], G: pix[i*3+1], B: pix[i*3+2], A: 255})
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// scanTokens reads whitespace-separated header tokens, skipping # comments.
// Exactly one whitespace byte follows the last token, before the pixel data.
func scanTokens(br *bufio.Reader, dst ...any) error {
	for _, d := range dst {
		tok, err := nextToken(br)
		if err != nil {
			return err
		}
		switch p := d.(type) {
		case *string:
			*p = tok
		case *int:
			if _, err := fmt.Sscanf(tok, "%d", p); err != nil {
				return fmt.Errorf("bad number %q", tok)
			}
		}
	}
	return nil
}

func nextToken(br *bufio.Reader) (string, error) {
	var tok []byte
	for {
		c, err := br.ReadByte()
		if err != nil {
			if errors.Is(err, io.EOF) && len(tok) > 0 {
				return string(tok), nil
			}
			return "", err
		}
		switch {
		case c == '#' && len(tok) == 0:
			if _, err := br.ReadString('\n'); err != nil {
				return "", err
			}
		case c == ' ' || c == '\n' || c == '\t' || c == '\r':
			if len(tok) > 0 {
				return string(tok), nil
			}
		default:
			tok = append(tok, c)
		}
	}
}
