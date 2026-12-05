package attachment

import "encoding/binary"

// Dimensions reads the frame header without expanding compressed pixels.
// Zero on either axis means the header cannot be used for size checks.
func Dimensions(data []byte, mime string) (uint32, uint32) {
	be, le := binary.BigEndian, binary.LittleEndian
	switch mime {
	case "image/png":
		if len(data) >= 24 && string(data[12:16]) == "IHDR" {
			return be.Uint32(data[16:]), be.Uint32(data[20:])
		}
	case "image/gif":
		if len(data) >= 10 {
			return uint32(le.Uint16(data[6:])), uint32(le.Uint16(data[8:]))
		}
	case "image/webp":
		if len(data) < 16 {
			break
		}
		switch string(data[12:16]) {
		case "VP8 ":
			if len(data) >= 30 && string(data[23:26]) == "\x9d\x01\x2a" {
				return uint32(le.Uint16(data[26:]) & 0x3fff), uint32(le.Uint16(data[28:]) & 0x3fff)
			}
		case "VP8L":
			if len(data) >= 25 && data[20] == 0x2f {
				bits := le.Uint32(data[21:])
				return (bits & 0x3fff) + 1, ((bits >> 14) & 0x3fff) + 1
			}
		case "VP8X":
			if len(data) >= 30 {
				return (le.Uint32(data[24:]) & 0xffffff) + 1, (le.Uint32(data[26:]) >> 8) + 1
			}
		}
	case "image/jpeg":
		at := 2
		for segments := 0; segments < 4096 && at+2 <= len(data) && data[at] == 0xff; segments++ {
			m := data[at+1]
			switch {
			case m == 0xff:
				at++
			case m == 1 || m >= 0xd0 && m <= 0xd8:
				at += 2
			case m == 0xd9 || m == 0xda || at+4 > len(data):
				return 0, 0
			default:
				n := int(be.Uint16(data[at+2:]))
				if n < 2 {
					return 0, 0
				}
				if m >= 0xc0 && m <= 0xcf && m != 0xc4 && m != 0xc8 && m != 0xcc && at+9 <= len(data) {
					return uint32(be.Uint16(data[at+7:])), uint32(be.Uint16(data[at+5:]))
				}
				at += 2 + n
			}
		}
	}
	return 0, 0
}
