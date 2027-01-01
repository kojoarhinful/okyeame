package audio

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestWrapPCMHeader(t *testing.T) {
	pcm := make([]byte, 3200)
	wav := WrapPCM(pcm, 16000)
	if string(wav[0:4]) != "RIFF" || string(wav[8:12]) != "WAVE" {
		t.Fatalf("missing RIFF/WAVE header")
	}
	if got := binary.LittleEndian.Uint32(wav[24:28]); got != 16000 {
		t.Fatalf("sample rate = %d", got)
	}
	if got := binary.LittleEndian.Uint32(wav[40:44]); got != uint32(len(pcm)) {
		t.Fatalf("data length = %d", got)
	}
}

func TestWriterPatchesHeaderOnClose(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "meeting.wav")
	w, err := NewWriter(path, 16000)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Write(make([]byte, 640)); err != nil {
		t.Fatal(err)
	}
	if err := w.Write(make([]byte, 128)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 44+768 {
		t.Fatalf("file length = %d", len(raw))
	}
	if got := binary.LittleEndian.Uint32(raw[40:44]); got != 768 {
		t.Fatalf("data length in header = %d", got)
	}
	if got := binary.LittleEndian.Uint32(raw[4:8]); got != 36+768 {
		t.Fatalf("riff length = %d", got)
	}
}
