package web

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
)

const iconSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 512 512" role="img" aria-label="Gemini Hands">
  <rect width="512" height="512" rx="112" fill="#123047"/>
  <g fill="#F6C945">
    <ellipse cx="256" cy="318" rx="108" ry="128"/>
    <rect x="198" y="78" width="38" height="210" rx="19"/>
    <rect x="244" y="54" width="40" height="230" rx="20"/>
    <rect x="292" y="78" width="36" height="205" rx="18"/>
    <rect x="336" y="118" width="32" height="170" rx="16"/>
    <ellipse cx="148" cy="278" rx="42" ry="72"/>
  </g>
  <path fill="#F4F1DE" d="M412 78l18 44 48 10-38 30 12 46-40-26-40 26 12-46-38-30 48-10z"/>
</svg>`

func iconPNG() []byte {
	const size = 512
	raw := make([]byte, size*(1+size*4))
	for y := 0; y < size; y++ {
		row := raw[y*(1+size*4):]
		row[0] = 0
		for x := 0; x < size; x++ {
			px := row[1+x*4:]
			px[0], px[1], px[2], px[3] = 0x12, 0x30, 0x47, 0xff
			if inside(x, y, 256, 318, 108, 128) || inside(x, y, 148, 278, 42, 72) {
				px[0], px[1], px[2] = 0xf6, 0xc9, 0x45
			}
		}
	}
	var z bytes.Buffer
	w := zlib.NewWriter(&z)
	_, _ = w.Write(raw)
	_ = w.Close()
	return pngChunk(size, z.Bytes())
}

func inside(x, y, cx, cy, rx, ry int) bool {
	dx, dy := x-cx, y-cy
	return dx*dx*ry*ry+dy*dy*rx*rx <= rx*rx*ry*ry
}

func pngChunk(size int, compressed []byte) []byte {
	var b bytes.Buffer
	b.Write([]byte{137, 80, 78, 71, 13, 10, 26, 10})
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], uint32(size))
	binary.BigEndian.PutUint32(ihdr[4:], uint32(size))
	ihdr[8] = 8
	ihdr[9] = 6
	writeChunk(&b, "IHDR", ihdr)
	writeChunk(&b, "IDAT", compressed)
	writeChunk(&b, "IEND", nil)
	return b.Bytes()
}

func writeChunk(b *bytes.Buffer, kind string, data []byte) {
	var lenb [4]byte
	binary.BigEndian.PutUint32(lenb[:], uint32(len(data)))
	b.Write(lenb[:])
	b.WriteString(kind)
	b.Write(data)
	sum := crc32.NewIEEE()
	_, _ = sum.Write([]byte(kind))
	_, _ = sum.Write(data)
	var crc [4]byte
	binary.BigEndian.PutUint32(crc[:], sum.Sum32())
	b.Write(crc[:])
}

// PNG returns the served icon bytes.
func PNG() []byte { return iconPNG() }

// SVGDataURI returns a base64 data URI for the SVG server icon.
func SVGDataURI() string {
	return "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(iconSVG))
}
