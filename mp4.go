package main

import "encoding/binary"

// Read only the leading MP4 boxes. Even when a parent extends beyond the
// buffered prefix, the track header inside it may already be complete.
func box(data []byte, name string) (payload, rest []byte) {
	for len(data) >= 8 {
		size := uint64(binary.BigEndian.Uint32(data))
		header := 8
		switch size {
		case 0:
			size = uint64(len(data))
		case 1:
			if len(data) < 16 {
				return nil, nil
			}
			size, header = binary.BigEndian.Uint64(data[8:]), 16
		}
		if size < uint64(header) {
			return nil, nil
		}
		end := min(size, uint64(len(data)))
		if string(data[4:8]) == name {
			return data[header:end], data[end:]
		}
		data = data[end:]
	}
	return nil, nil
}

func mp4Metadata(prefix []byte) (width, height, seconds int) {
	moov, _ := box(prefix, "moov")
	mvhd, _ := box(moov, "mvhd")
	be := binary.BigEndian
	var ticks, scale uint64
	switch {
	case len(mvhd) >= 20 && mvhd[0] == 0:
		scale, ticks = uint64(be.Uint32(mvhd[12:])), uint64(be.Uint32(mvhd[16:]))
	case len(mvhd) >= 32 && mvhd[0] == 1:
		scale, ticks = uint64(be.Uint32(mvhd[20:])), be.Uint64(mvhd[24:])
	}
	if scale != 0 && ticks > 0 && ticks <= 86400*scale {
		seconds = max(1, int((ticks+scale/2)/scale))
	}
	for len(moov) > 0 {
		track, rest := box(moov, "trak")
		moov = rest
		media, _ := box(track, "mdia")
		handler, _ := box(media, "hdlr")
		if len(handler) < 12 || string(handler[8:12]) != "vide" {
			continue
		}
		h, _ := box(track, "tkhd")
		// Version 1 has wider timestamps and duration. Both versions use
		// a 36-byte transform matrix followed by two 16.16 display sizes.
		if len(h) < 84 || h[0] > 1 {
			continue
		}
		matrix := 40 + 12*int(h[0])
		if len(h) < matrix+44 {
			continue
		}
		m := h[matrix:]
		width, height = int(be.Uint16(m[36:])), int(be.Uint16(m[40:]))
		if be.Uint32(m) == 0 && be.Uint32(m[16:]) == 0 && be.Uint32(m[4:]) != 0 && be.Uint32(m[12:]) != 0 {
			width, height = height, width // 90° or 270° rotation
		}
		return
	}
	return
}
