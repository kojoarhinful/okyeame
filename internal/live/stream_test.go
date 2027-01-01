package live

import (
	"context"
	"sync"
	"testing"
	"time"

	"okyeame/internal/connectors"
)

type fakeAudioStream struct {
	mu      sync.Mutex
	audio   []byte
	closed  bool
	onClose func()
}

func (f *fakeAudioStream) WriteAudio(pcm []byte) error {
	f.mu.Lock()
	f.audio = append(f.audio, pcm...)
	f.mu.Unlock()
	return nil
}

func (f *fakeAudioStream) Close() error {
	f.mu.Lock()
	already := f.closed
	f.closed = true
	cb := f.onClose
	f.mu.Unlock()
	if !already && cb != nil {
		cb()
	}
	return nil
}

type fakeStreamer struct {
	mu       sync.Mutex
	enabled  bool
	opened   int
	opts     connectors.StreamOptions
	onEvent  func(connectors.StreamEvent)
	stream   *fakeAudioStream
	openGate chan struct{}
}

func (f *fakeStreamer) StreamEnabled() bool { return f.enabled }

func (f *fakeStreamer) OpenStream(ctx context.Context, opts connectors.StreamOptions, onEvent func(connectors.StreamEvent)) (connectors.AudioStream, error) {
	f.mu.Lock()
	f.opened++
	f.opts = opts
	f.onEvent = onEvent
	f.stream = &fakeAudioStream{}
	stream := f.stream
	f.mu.Unlock()
	if f.openGate != nil {
		<-f.openGate
	}
	return stream, nil
}

func (f *fakeStreamer) emit(ev connectors.StreamEvent) {
	f.mu.Lock()
	cb := f.onEvent
	f.mu.Unlock()
	if cb != nil {
		cb(ev)
	}
}

func TestWebSocketStreamShowsInterimThenCommitsFinal(t *testing.T) {
	asr := &fakeASR{}
	st := &fakeStreamer{enabled: true}
	p := newTestPipeline(t, Options{ASR: asr, Streamer: st})
	m, err := p.Start(context.Background(), "Streaming")
	if err != nil {
		t.Fatal(err)
	}
	feed(t, p, m.ID, SourceMic, 200)
	waitFor(t, "stream opened", func() bool {
		st.mu.Lock()
		defer st.mu.Unlock()
		return st.opened == 1
	})
	st.mu.Lock()
	if st.opts.SampleRate != sampleRate || st.opts.Diarize {
		t.Fatalf("mic stream opts = %+v", st.opts)
	}
	stream := st.stream
	st.mu.Unlock()

	// Audio reaches the stream rather than the REST transcriber.
	waitFor(t, "audio forwarded", func() bool {
		stream.mu.Lock()
		defer stream.mu.Unlock()
		return len(stream.audio) == len(pcmForMillis(200))
	})
	spk := 0
	st.emit(connectors.StreamEvent{
		Type: "Results", Transcript: "hello",
		Words: []connectors.Word{{Word: "hello", Punctuated: "Hello", Start: 0, End: 0.2, Speaker: &spk}},
	})
	waitFor(t, "interim text", func() bool {
		snap, err := p.Meeting(m.ID)
		if err != nil {
			return false
		}
		in, ok := snap.Interim[SourceMic]
		return ok && in.Text == "Hello" && in.Speaker == "You"
	})
	if asr.count() != 0 {
		t.Fatalf("REST ASR calls = %d, want 0", asr.count())
	}

	st.emit(connectors.StreamEvent{
		Type: "Results", Transcript: "hello everyone.", IsFinal: true, SpeechFinal: true,
		Words: []connectors.Word{
			{Word: "hello", Punctuated: "Hello", Start: 0, End: 0.2, Speaker: &spk},
			{Word: "everyone", Punctuated: "everyone.", Start: 0.2, End: 0.5, Speaker: &spk},
		},
	})
	waitFor(t, "final segment", func() bool {
		snap, err := p.Meeting(m.ID)
		return err == nil && len(snap.Segments) == 1 && len(snap.Interim) == 0
	})
	snap, err := p.Meeting(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	seg := snap.Segments[0]
	if seg.Text != "Hello everyone." || seg.Speaker != "You" || seg.Source != SourceMic {
		t.Fatalf("segment = %+v", seg)
	}
	if seg.End < 0.49 || seg.End > 0.51 {
		t.Fatalf("segment end = %v, want 0.5", seg.End)
	}

	if _, err := p.Stop(context.Background(), m.ID); err != nil {
		t.Fatal(err)
	}
	stream.mu.Lock()
	closed := stream.closed
	stream.mu.Unlock()
	if !closed {
		t.Fatal("stream was not closed on stop")
	}
	_ = time.Second
}
