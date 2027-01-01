package live

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"okyeame/internal/connectors"
	"okyeame/internal/meetings"
)

// wsBuilder accumulates finalized words for the utterance currently being
// spoken on one streaming connection.
type wsBuilder struct {
	text  string
	words []timedWord
}

type wsConnState struct {
	id     int
	offset float64 // seconds from the meeting start where this connection began
	active bool
	b      wsBuilder
}

// wsSource owns the state shared by one source's streaming connections and
// callbacks. Callbacks run on the socket reader goroutine; the writer
// goroutine only touches this state through the same mutex.
type wsSource struct {
	s       *Session
	st      *streamState
	mu      sync.Mutex
	seen    map[int]bool
	conns   map[int]*wsConnState
	current *wsConnState
	connID  int
}

func (o *wsSource) newConn(offset float64) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.connID++
	c := &wsConnState{id: o.connID, offset: offset, active: true}
	o.conns[c.id] = c
	o.current = c
	return c.id
}

func (o *wsSource) dropConn(id int) {
	o.mu.Lock()
	if c := o.conns[id]; c != nil {
		c.active = false
		delete(o.conns, id)
	}
	if o.current != nil && o.current.id == id {
		o.current = nil
	}
	o.mu.Unlock()
}

// finishCurrent flushes whatever has been finalized on the active connection
// and ignores any later callbacks from it.
func (o *wsSource) finishCurrent() {
	o.mu.Lock()
	defer o.mu.Unlock()
	c := o.current
	if c == nil {
		return
	}
	c.active = false
	delete(o.conns, c.id)
	o.current = nil
	o.flushLocked(c)
}

func (o *wsSource) labelLocked(source string, sid *int) string {
	switch source {
	case SourceMic:
		return "You"
	case SourceTab:
		return speakerLabel(source, sid, len(o.seen))
	case SourceRoom:
		if sid == nil {
			return "Speaker"
		}
		return fmt.Sprintf("Speaker %d", *sid+1)
	default:
		return "Speaker"
	}
}

func (o *wsSource) noteSpeakersLocked(words []timedWord) {
	for _, w := range words {
		if w.speaker != nil {
			o.seen[*w.speaker] = true
		}
	}
}

func joinText(prev, next string) string {
	prev = strings.TrimSpace(prev)
	next = strings.TrimSpace(next)
	if prev == "" {
		return next
	}
	if next == "" {
		return prev
	}
	if needsSpace(prev, next) {
		return prev + " " + next
	}
	return prev + next
}

func (o *wsSource) timedWords(ev connectors.StreamEvent, offset float64) []timedWord {
	var out []timedWord
	for _, w := range ev.Words {
		text := strings.TrimSpace(w.Punctuated)
		if text == "" {
			text = strings.TrimSpace(w.Word)
		}
		if text == "" {
			continue
		}
		ws := offset + w.Start
		we := offset + w.End
		if we <= ws {
			we = ws + 0.04
		}
		out = append(out, timedWord{text: text, start: ws, end: we, speaker: w.Speaker})
	}
	if len(out) == 0 && strings.TrimSpace(ev.Transcript) != "" {
		ws := offset + ev.Start
		we := ws + ev.Duration
		if we <= ws {
			we = ws + 0.2
		}
		out = append(out, timedWord{text: strings.TrimSpace(ev.Transcript), start: ws, end: we})
	}
	return out
}

func (o *wsSource) onEvent(id int, ev connectors.StreamEvent) {
	if ev.Type != "Results" {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.handleLocked(id, ev)
}

func (o *wsSource) handleLocked(id int, ev connectors.StreamEvent) {
	c := o.conns[id]
	if c == nil || !c.active {
		return
	}
	words := o.timedWords(ev, c.offset)
	o.noteSpeakersLocked(words)
	transcript := strings.TrimSpace(ev.Transcript)
	if len(words) > 0 {
		// Word timings carry punctuation and speaker ids, so prefer them over
		// the plain transcript when both are present.
		transcript = wordsText(words)
	}

	if !ev.IsFinal {
		text := joinText(c.b.text, transcript)
		if text == "" {
			return
		}
		start := 0.0
		if len(c.b.words) > 0 {
			start = c.b.words[0].start
		} else if len(words) > 0 {
			start = words[0].start
		} else {
			start = c.offset + ev.Start
		}
		var sid *int
		if len(words) > 0 {
			sid = words[len(words)-1].speaker
		} else if len(c.b.words) > 0 {
			sid = c.b.words[len(c.b.words)-1].speaker
		}
		o.s.setInterim(o.st.source, meetings.Interim{
			Speaker: o.labelLocked(o.st.source, sid),
			Start:   start,
			Text:    strings.Join(strings.Fields(text), " "),
		})
		return
	}

	if transcript != "" {
		c.b.text = joinText(c.b.text, transcript)
	}
	if len(words) > 0 {
		c.b.words = append(c.b.words, words...)
		if c.b.text == "" {
			c.b.text = wordsText(words)
		}
	}
	if c.b.text == "" {
		if ev.SpeechFinal {
			o.flushLocked(c)
		}
		return
	}

	duration := 0.0
	if len(c.b.words) > 0 {
		duration = c.b.words[len(c.b.words)-1].end - c.b.words[0].start
	}
	if ev.SpeechFinal || duration >= 12 || len(c.b.text) >= 320 {
		o.flushLocked(c)
		return
	}

	// Show the finalized-so-far part while the speaker keeps going.
	var sid *int
	if len(words) > 0 {
		sid = words[len(words)-1].speaker
	} else if len(c.b.words) > 0 {
		sid = c.b.words[len(c.b.words)-1].speaker
	}
	start := c.offset + ev.Start
	if len(c.b.words) > 0 {
		start = c.b.words[0].start
	}
	o.s.setInterim(o.st.source, meetings.Interim{
		Speaker: o.labelLocked(o.st.source, sid),
		Start:   start,
		Text:    c.b.text,
	})
}

func wordsText(words []timedWord) string {
	var text string
	for i, w := range words {
		if i > 0 && needsSpace(text, w.text) {
			text += " "
		}
		text += w.text
	}
	return text
}

// flushLocked turns the accumulated utterance into final segments, clears the
// interim preview, and resets the builder.
func (o *wsSource) flushLocked(c *wsConnState) {
	words := c.b.words
	text := strings.TrimSpace(c.b.text)
	c.b = wsBuilder{}
	if len(words) == 0 {
		if text != "" {
			// Deepgram returned text without word timings.
			o.s.commitSegments(o.st.source, []meetings.Segment{{
				Start:   c.offset,
				End:     c.offset + 0.2,
				Speaker: o.labelLocked(o.st.source, nil),
				Source:  o.st.source,
				Text:    text,
			}})
		} else {
			o.s.clearInterim(o.st.source)
		}
		return
	}
	segs := segmentsFromTimedWords(o.st.source, words, func(sid *int) string {
		return o.labelLocked(o.st.source, sid)
	})
	if len(segs) == 0 {
		o.s.clearInterim(o.st.source)
		return
	}
	o.s.commitSegments(o.st.source, segs)
}

// runStreamWS sends audio to Deepgram's realtime WebSocket for one source. It
// reconnects on transient failures and falls back to the REST transcriber if
// streaming cannot be established.
// takePending removes and returns the PCM queued for the WebSocket writer.
func (s *Session) takePending(st *streamState) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st.mode != modeWS || len(st.pendingPCM) == 0 {
		return nil
	}
	pcm := st.pendingPCM
	st.pendingPCM = nil
	return pcm
}

// requeuePending puts unsent PCM back at the front of the queue after a failed
// write so the next stream connection delivers it in order.
func (s *Session) requeuePending(st *streamState, pcm []byte) {
	if len(pcm) == 0 {
		return
	}
	s.mu.Lock()
	if st.mode == modeWS {
		st.pendingPCM = append(append([]byte(nil), pcm...), st.pendingPCM...)
	}
	s.mu.Unlock()
}

func (s *Session) runStreamWS(st *streamState) {
	defer close(st.finished)
	o := &wsSource{s: s, st: st, seen: map[int]bool{}, conns: map[int]*wsConnState{}}
	opts := connectors.StreamOptions{
		SampleRate: sampleRate,
		Diarize:    st.source == SourceRoom || st.source == SourceTab,
	}

	var stream connectors.AudioStream
	var sentSamples int64

	open := func() bool {
		id := o.newConn(s.streamBase(st) + float64(sentSamples)/sampleRate)
		stx, err := s.p.streamer.OpenStream(s.ctx, opts, func(ev connectors.StreamEvent) {
			o.onEvent(id, ev)
		})
		if err != nil {
			o.dropConn(id)
			if s.ctx.Err() == nil {
				s.p.logf("live stream for %s failed to open: %v", sourceLabel(st.source), err)
			}
			return false
		}
		stream = stx
		return true
	}

	// First connection: try a few times, then switch to REST.
	firstOK := false
	for attempt := 0; attempt < 3 && !firstOK; attempt++ {
		if attempt > 0 {
			select {
			case <-st.closeCh:
				return
			case <-time.After(time.Duration(attempt) * 300 * time.Millisecond):
			}
		}
		firstOK = open()
	}
	if !firstOK {
		s.fallbackToREST(st, o, 0)
		return
	}

	reconnectFailures := 0
	// drainPending writes everything queued for the socket. It reports false
	// after a failed write, leaving the stream closed for reconnect.
	drainPending := func() bool {
		for {
			chunk := s.takePending(st)
			if len(chunk) == 0 {
				return true
			}
			if err := stream.WriteAudio(chunk); err != nil {
				s.requeuePending(st, chunk)
				return false
			}
			sentSamples += int64(len(chunk) / 2)
		}
	}

	for {
		if stream == nil {
			if reconnectFailures >= 3 {
				s.fallbackToREST(st, o, sentSamples)
				return
			}
			backoff := time.Duration(300*(1<<reconnectFailures)) * time.Millisecond
			reconnectFailures++
			select {
			case <-st.closeCh:
				return
			case <-time.After(backoff):
			}
			if !open() {
				continue
			}
			reconnectFailures = 0
			if !drainPending() {
				o.finishCurrent()
				_ = stream.Close()
				stream = nil
			}
			continue
		}
		if !drainPending() {
			o.finishCurrent()
			_ = stream.Close()
			stream = nil
			continue
		}

		select {
		case <-st.closeCh:
			// Send whatever is still queued before closing so no audio at the
			// end of the meeting is lost.
			for {
				chunk := s.takePending(st)
				if len(chunk) == 0 {
					break
				}
				if err := stream.WriteAudio(chunk); err == nil {
					sentSamples += int64(len(chunk) / 2)
				}
			}
			_ = stream.Close()
			o.finishCurrent()
			return

		case <-st.wsNotify:
		}
	}
}

// fallbackToREST switches a dropped streaming source to REST transcription
// from the first sample that was never delivered to a stream.
func (s *Session) fallbackToREST(st *streamState, o *wsSource, sentSamples int64) {
	o.finishCurrent()
	s.mu.Lock()
	st.mode = modeREST
	st.wsNotify = nil
	st.pendingPCM = nil
	start := sentSamples
	if start < st.bufferStart {
		start = st.bufferStart
	}
	if start > st.totalSamples {
		start = st.totalSamples
	}
	st.scanSample = start
	st.committedEnd = start
	st.inSpeech = false
	st.noiseFloor = 80
	st.silentFrames = 0
	st.voicedTotal = 0
	st.lastInterimSample = 0
	s.mu.Unlock()
	select {
	case st.notify <- struct{}{}:
	default:
	}
	s.addWarning("stream-fallback", fmt.Sprintf("Realtime streaming for %s was interrupted; using REST transcription instead.", sourceLabel(st.source)))
	s.runRESTLoop(st)
}

// runRESTLoop watches a REST-mode source until the meeting stops.
func (s *Session) runRESTLoop(st *streamState) {
	s.drainStream(st, false)
	for {
		select {
		case <-st.notify:
			s.drainStream(st, false)
		case <-st.closeCh:
			s.drainStream(st, true)
			return
		}
	}
}
