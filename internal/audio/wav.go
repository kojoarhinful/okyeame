// Package audio handles the PCM audio that flows between the browser, the
// recorder, and Deepgram. Everything in Okyeame is 16 kHz mono 16-bit PCM.
package audio

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
)

const SampleRate = 16000

// WrapPCM adds a WAV header to raw mono 16-bit PCM.
func WrapPCM(pcm []byte, sampleRate int) []byte {
	if sampleRate <= 0 {
		sampleRate = SampleRate
	}
	out := make([]byte, 44+len(pcm))
	copy(out[44:], pcm)
	writeHeader(out[:44], len(pcm), sampleRate)
	return out
}

func writeHeader(h []byte, pcmLen, sampleRate int) {
	copy(h[0:4], "RIFF")
	binary.LittleEndian.PutUint32(h[4:8], uint32(36+pcmLen))
	copy(h[8:12], "WAVE")
	copy(h[12:16], "fmt ")
	binary.LittleEndian.PutUint32(h[16:20], 16) // PCM fmt chunk size
	binary.LittleEndian.PutUint16(h[20:22], 1)  // PCM
	binary.LittleEndian.PutUint16(h[22:24], 1)  // mono
	binary.LittleEndian.PutUint32(h[24:28], uint32(sampleRate))
	binary.LittleEndian.PutUint32(h[28:32], uint32(sampleRate*2)) // byte rate
	binary.LittleEndian.PutUint16(h[32:34], 2)                    // block align
	binary.LittleEndian.PutUint16(h[34:36], 16)                   // bits per sample
	copy(h[36:40], "data")
	binary.LittleEndian.PutUint32(h[40:44], uint32(pcmLen))
}

// Writer streams raw PCM into a WAV file and patches the header on Close.
type Writer struct {
	file       *os.File
	sampleRate int
	dataLen    int64
	closed     bool
}

func NewWriter(path string, sampleRate int) (*Writer, error) {
	if sampleRate <= 0 {
		sampleRate = SampleRate
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	header := make([]byte, 44)
	writeHeader(header, 0, sampleRate)
	if _, err := f.Write(header); err != nil {
		_ = f.Close()
		return nil, err
	}
	return &Writer{file: f, sampleRate: sampleRate}, nil
}

func (w *Writer) Write(pcm []byte) error {
	if w == nil || w.closed {
		return errors.New("audio writer is closed")
	}
	if len(pcm)%2 != 0 {
		return fmt.Errorf("pcm length %d is not 16-bit aligned", len(pcm))
	}
	n, err := w.file.Write(pcm)
	w.dataLen += int64(n)
	return err
}

func (w *Writer) Bytes() int64 {
	if w == nil {
		return 0
	}
	return w.dataLen
}

func (w *Writer) Close() error {
	if w == nil || w.closed {
		return nil
	}
	w.closed = true
	header := make([]byte, 44)
	if w.dataLen > int64(^uint32(0))-36 {
		_ = w.file.Close()
		return errors.New("recording is too large for a WAV file")
	}
	writeHeader(header, int(w.dataLen), w.sampleRate)
	if _, err := w.file.WriteAt(header, 0); err != nil {
		_ = w.file.Close()
		return err
	}
	if err := w.file.Sync(); err != nil {
		_ = w.file.Close()
		return err
	}
	return w.file.Close()
}
