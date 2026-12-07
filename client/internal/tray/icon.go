package tray

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"runtime"
)

const size = 32 // icon edge in pixels

var stateColors = map[string]color.RGBA{
	"synced":  {0x16, 0xa3, 0x4a, 0xff},
	"syncing": {0x25, 0x63, 0xeb, 0xff},
	"paused":  {0x9c, 0xa3, 0xaf, 0xff},
	"offline": {0x4b, 0x55, 0x63, 0xff},
	"error":   {0xdc, 0x26, 0x26, 0xff},
}

// iconFor draws a filled dot in the state's colour: PNG, wrapped in an ICO on Windows.
func iconFor(state string) []byte {
	c, ok := stateColors[state]
	if !ok {
		c = stateColors["offline"]
	}
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	for y := range size {
		for x := range size {
			dx, dy := x-size/2, y-size/2
			if dx*dx+dy*dy <= 13*13 {
				img.Set(x, y, c)
			}
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	if runtime.GOOS == "windows" {
		return pngToICO(buf.Bytes())
	}
	return buf.Bytes()
}

// pngToICO wraps one PNG image in an ICO container (Windows Vista+ accepts PNG entries).
func pngToICO(p []byte) []byte {
	var b bytes.Buffer
	_ = binary.Write(&b, binary.LittleEndian, [3]uint16{0, 1, 1})            // reserved, type icon, 1 image
	b.Write([]byte{byte(size), byte(size), 0, 0})                            // width, height, palette, reserved
	_ = binary.Write(&b, binary.LittleEndian, [2]uint16{1, 32})              // planes, bits per pixel
	_ = binary.Write(&b, binary.LittleEndian, [2]uint32{uint32(len(p)), 22}) //nolint:gosec // a 32x32 PNG is a few hundred bytes
	b.Write(p)
	return b.Bytes()
}
