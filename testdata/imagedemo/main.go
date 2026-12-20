// imagedemo encodes and decodes PNG/GIF/JPEG images through the image
// format registry (registered by package init functions).
package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
)

func main() {
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for i := 0; i < 8; i++ {
		img.Set(i, i, color.RGBA{255, uint8(i * 30), 0, 255})
	}
	var bufs []bytes.Buffer
	bufs = append(bufs, bytes.Buffer{}, bytes.Buffer{}, bytes.Buffer{})
	png.Encode(&bufs[0], img)
	gif.Encode(&bufs[1], img, nil)
	jpeg.Encode(&bufs[2], img, nil)
	for i := range bufs {
		m, format, err := image.Decode(&bufs[i])
		if err != nil {
			fmt.Println("decode error:", err)
			continue
		}
		fmt.Println(format, m.Bounds(), m.ColorModel() != nil)
	}
}
