package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net/http"
	"strings"
	"testing"
)

func atom(kind string, contents ...[]byte) []byte {
	data := bytes.Join(contents, nil)
	header := binary.BigEndian.AppendUint32(nil, uint32(8+len(data)))
	return append(append(header, kind...), data...)
}

func testMovie(width, height uint16, version byte, rotated bool) []byte {
	be := binary.BigEndian
	mvhd := make([]byte, 32)
	mvhd[0] = version
	if version == 0 {
		be.PutUint32(mvhd[12:], 1000)
		be.PutUint32(mvhd[16:], 72653)
	} else {
		be.PutUint32(mvhd[20:], 1000)
		be.PutUint64(mvhd[24:], 72653)
	}
	h := make([]byte, 84+12*int(version))
	h[0] = version
	m := h[len(h)-44:]
	if rotated {
		be.PutUint32(m[4:], 0x10000)
		be.PutUint32(m[12:], 0xffff0000)
	} else {
		be.PutUint32(m, 0x10000)
		be.PutUint32(m[16:], 0x10000)
	}
	be.PutUint16(m[36:], width)
	be.PutUint16(m[40:], height)
	track := func(kind string, header []byte) []byte {
		return atom("trak", atom("tkhd", header), atom("mdia", atom("hdlr", make([]byte, 8), []byte(kind))))
	}
	return append(atom("ftyp", []byte("isom")), atom("moov", atom("mvhd", mvhd),
		track("soun", make([]byte, 84)), track("vide", h), atom("free", make([]byte, 1024)))...)
}

func TestMP4Metadata(t *testing.T) {
	for _, tt := range []struct {
		w, h         uint16
		version      byte
		rotated      bool
		wantW, wantH int
	}{
		{720, 1280, 0, false, 720, 1280},
		{1920, 1080, 1, true, 1080, 1920},
		{1280, 720, 1, false, 1280, 720},
		{1080, 1080, 0, false, 1080, 1080},
	} {
		data := testMovie(tt.w, tt.h, tt.version, tt.rotated)
		w, h, d := mp4Metadata(data[:512])
		if w != tt.wantW || h != tt.wantH || d != 73 {
			t.Fatalf("%+v: got %d × %d, %d s", tt, w, h, d)
		}
	}
}

func TestNoTrackHeader(t *testing.T) {
	for _, p := range [][]byte{nil, {0, 0, 0, 1, 'm', 'o', 'o', 'v'}, testMovie(720, 1280, 0, false)[:80], atom("mdat", []byte("tkhd"))} {
		w, h, _ := mp4Metadata(p)
		if w != 0 || h != 0 {
			t.Fatal("guessed dimensions in incomplete file")
		}
	}
	const data = "ftyp_sample_without_track"
	mock(t, func(r *http.Request) (*http.Response, error) {
		raw, err := io.ReadAll(r.Body)
		if err != nil || !strings.Contains(string(raw), "name=\"width\"\r\n\r\n1080\r\n") || !strings.Contains(string(raw), "name=\"height\"\r\n\r\n1920\r\n") {
			t.Fatal("missing fallback size")
		}
		return response("application/json", `{"ok":true,"result":{}}`), nil
	})
	if err := (bot{"https://api.example/"}).sendVideo(context.Background(), 1, reel{Width: 1080, Height: 1920}, response("video/mp4", data)); err != nil {
		t.Fatal(err)
	}
}
