package emojibridge

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"image"
	"image/gif"
	_ "image/jpeg"
	"image/png"
)

const maxImageBytes = 1 << 20

// Images are decoded before being returned to a browser or another server.
// No SVG, redirects, externally supplied image URLs or unbounded pixel buffers.
func normalize(raw []byte) (data []byte, mime, digest string, err error) {
	if len(raw) == 0 || len(raw) > maxImageBytes {
		return nil, "", "", fmt.Errorf("emoji image exceeds 1 MiB")
	}
	cfg, format, e := image.DecodeConfig(bytes.NewReader(raw))
	if e != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 1024 || cfg.Height > 1024 {
		return nil, "", "", fmt.Errorf("unsupported emoji image")
	}
	if format == "gif" {
		if cfg.Width > 128 || cfg.Height > 128 {
			return nil, "", "", fmt.Errorf("animated GIF must be at most 128×128")
		}
		if !boundedGIF(raw) {
			return nil, "", "", fmt.Errorf("invalid GIF or too many frames")
		}
		g, e := gif.DecodeAll(bytes.NewReader(raw))
		if e != nil || len(g.Image) > 128 {
			return nil, "", "", fmt.Errorf("invalid GIF or too many frames")
		}
		h := sha256.New()
		fmt.Fprint(h, g.LoopCount, g.Delay, g.Disposal, g.Config.Width, g.Config.Height, g.BackgroundIndex)
		for _, frame := range g.Image {
			fmt.Fprint(h, frame.Bounds())
			for y := frame.Bounds().Min.Y; y < frame.Bounds().Max.Y; y++ {
				for x := frame.Bounds().Min.X; x < frame.Bounds().Max.X; x++ {
					r, g, b, a := frame.At(x, y).RGBA()
					fmt.Fprintf(h, "%04x%04x%04x%04x", r, g, b, a)
				}
			}
		}
		return raw, "image/gif", fmt.Sprintf("%x", h.Sum(nil)), nil
	}
	if format != "png" && format != "jpeg" {
		return nil, "", "", fmt.Errorf("only PNG, JPEG and GIF are supported")
	}
	im, _, e := image.Decode(bytes.NewReader(raw))
	if e != nil {
		return nil, "", "", fmt.Errorf("invalid emoji image")
	}
	w, h := cfg.Width, cfg.Height
	if w > 128 || h > 128 {
		if w >= h {
			h = max(1, h*128/w)
			w = 128
		} else {
			w = max(1, w*128/h)
			h = 128
		}
	}
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			dst.Set(x, y, im.At(im.Bounds().Min.X+x*cfg.Width/w, im.Bounds().Min.Y+y*cfg.Height/h))
		}
	}
	var out bytes.Buffer
	if e = png.Encode(&out, dst); e != nil {
		return nil, "", "", e
	}
	return out.Bytes(), "image/png", fmt.Sprintf("%x", sha256.Sum256(out.Bytes())), nil
}

// Validate the compressed GIF block structure before DecodeAll allocates frames.
func boundedGIF(raw []byte) bool {
	if len(raw) < 13 {
		return false
	}
	pos := 13
	if raw[10]&0x80 != 0 {
		pos += 3 * (1 << ((raw[10] & 7) + 1))
	}
	frames := 0
	blocks := func() bool {
		for pos < len(raw) {
			n := int(raw[pos])
			pos++
			if n == 0 {
				return true
			}
			pos += n
			if pos > len(raw) {
				return false
			}
		}
		return false
	}
	for pos < len(raw) {
		tag := raw[pos]
		pos++
		switch tag {
		case 0x3b:
			return frames > 0
		case 0x21:
			if pos >= len(raw) {
				return false
			}
			pos++
			if !blocks() {
				return false
			}
		case 0x2c:
			if pos+9 > len(raw) {
				return false
			}
			frames++
			if frames > 128 {
				return false
			}
			left, top := int(binary.LittleEndian.Uint16(raw[pos:])), int(binary.LittleEndian.Uint16(raw[pos+2:]))
			w, h := int(binary.LittleEndian.Uint16(raw[pos+4:])), int(binary.LittleEndian.Uint16(raw[pos+6:]))
			if w < 1 || h < 1 || left+w > 128 || top+h > 128 {
				return false
			}
			packed := raw[pos+8]
			pos += 9
			if packed&0x80 != 0 {
				pos += 3 * (1 << ((packed & 7) + 1))
			}
			if pos >= len(raw) {
				return false
			}
			pos++
			if !blocks() {
				return false
			}
		default:
			return false
		}
	}
	return false
}
