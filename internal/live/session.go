package live

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"okyeame/internal/audio"
	"okyeame/internal/meetings"
)

const (
	SourceTab  = "tab"
	SourceMic  = "mic"
	SourceRoom = "room"

	modeREST = "rest"
	modeWS   = "ws"

	// REST fallback (no Deepgram streaming key): an energy gate cuts audio into
	// utterances, and while someone is still talking the growing utterance is
	// re-transcribed every few hundred milliseconds for a live preview. Final
	// lines are written once the pause closes the utterance.
	frameSamples          = int64(sampleRate * 20 / 1000)  // 20ms energy frame
	endpointSilenceFrames = 27                             // 540ms of silence closes an utterance
	leadPadSamples        = int64(sampleRate * 150 / 1000) // audio kept before first voiced frame
	trailPadSamples       = int64(sampleRate * 180 / 1000) // audio kept after last voiced frame
	maxUtteranceSamples   = int64(sampleRate * 7)          // cut long monologues into 7s pieces
	minVoicedSamples      = int64(sampleRate * 150 / 1000) // ignore clicks and other sub-150ms blips
	bufferSamples         = int64(sampleRate * 12)         // retained recent PCM per source
	previewMinVoiced      = int64(sampleRate * 450 / 1000) // enough speech before a preview is useful
	previewStepSamples    = int64(sampleRate * 650 / 1000) // new audio between REST previews
)

func validSource(source string) bool {
	return source == SourceTab || source == SourceMic || source == SourceRoom
}

func sourceLabel(source string) string {
	switch source {
	case SourceTab:
		return "shared tab audio"
	case SourceMic:
		return "your microphone"
	case SourceRoom:
		return "room microphone"
	default:
		return "audio"
	}
}

type streamState struct {
	source string
	// base is when this source's first audio arrived, in seconds from the
	// meeting start. The speaker monitor can start later than the mic.
	base   float64
	writer *audio.Writer
	file   string // filename relative to the meeting folder

	buffer      []byte // recent PCM, starting at bufferStart
	bufferStart int64  // sample index of buffer[0]

	totalSamples int64   // all samples received for this source
	scanSample   int64   // next 20ms frame not yet checked for speech
	noiseFloor   float64 // adaptive RMS of non-speech audio
	inSpeech     bool
	speechStart  int64 // sample where the current utterance chunk starts
	lastVoiced   int64 // sample where the last voiced frame ends
	voicedTotal  int64 // voiced samples in the current utterance
	silentFrames int
	committedEnd int64 // end of the last emitted utterance, to avoid overlap

	mode              string
	pendingPCM        []byte        // PCM not yet written to a live WebSocket stream
	wsNotify          chan struct{} // wakes the WebSocket writer, cap 1
	lastInterimSample int64         // REST previews: newest sample covered by a preview

	notify   chan struct{}
	closeCh  chan struct{}
	finished chan struct{}
}

type Session struct {
	askMu  sync.Mutex // held while a question is answered
	p      *Pipeline
	id     string
	ctx    context.Context
	cancel context.CancelFunc

	// Stop takes the write lock; audio and questions take the read lock, so a
	// stop waits for in-flight questions and audio uploads to finish.
	life sync.RWMutex
	// mu protects the meeting copy, streams, and warnings.
	mu sync.Mutex
	// qaMu keeps question ids ordered and answers serialized.
	qaMu sync.Mutex

	meeting     *meetings.Meeting
	streams     map[string]*streamState
	stopped     bool
	warningSeen map[string]bool
	interim     map[string]meetings.Interim // in-progress text per source, never stored
}

// snapshot returns a copy of the meeting with the live interim transcript
// attached.
func (s *Session) snapshot() *meetings.Meeting {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := cloneMeeting(s.meeting)
	if len(s.interim) > 0 {
		m.Interim = make(map[string]meetings.Interim, len(s.interim))
		for k, v := range s.interim {
			m.Interim[k] = v
		}
		// live "You" text that is only the call coming out of the speakers
		if mic, ok := m.Interim[SourceMic]; ok && s.interimEchoLocked(mic) {
			delete(m.Interim, SourceMic)
		}
	}
	return m
}

func (s *Session) interimEchoLocked(mic meetings.Interim) bool {
	// live text has no end time, so estimate one from the number of words
	segment := func(source string, in meetings.Interim) meetings.Segment {
		end := in.Start + 0.4*float64(len(strings.Fields(in.Text)))
		return meetings.Segment{Source: source, Start: in.Start, End: end, Text: in.Text}
	}
	tabs := append([]meetings.Segment(nil), s.meeting.Segments...)
	if tab, ok := s.interim[SourceTab]; ok {
		tabs = append(tabs, segment(SourceTab, tab))
	}
	return micEchoesAny(segment(SourceMic, mic), tabs)
}

func (s *Session) setInterim(source string, in meetings.Interim) {
	in.Source = source
	s.mu.Lock()
	if !s.stopped {
		s.interim[source] = in
	}
	s.mu.Unlock()
}

func (s *Session) clearInterim(source string) {
	s.mu.Lock()
	delete(s.interim, source)
	s.mu.Unlock()
}

// commitSegments appends final transcript segments, clears the interim preview
// for that source, and saves the meeting.
func (s *Session) commitSegments(source string, segs []meetings.Segment) {
	if len(segs) == 0 {
		return
	}
	s.mu.Lock()
	s.meeting.Segments = mergeSegmentsLocked(s.meeting.Segments, segs)
	delete(s.interim, source)
	if err := s.p.store.Save(s.meeting); err != nil {
		s.p.logf("meeting %s: saving transcript failed: %v", s.id, err)
	}
	s.mu.Unlock()
}

func (s *Session) appendAudio(source string, pcm []byte) error {
	if len(pcm)%2 != 0 {
		return ErrBadAudio
	}
	s.life.RLock()
	defer s.life.RUnlock()
	if len(pcm) == 0 {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return ErrNotLive
	}
	st := s.streams[source]
	if st == nil {
		var err error
		st, err = s.startStreamLocked(source)
		if err != nil {
			return err
		}
		late := time.Since(s.meeting.StartedAt).Seconds() - float64(len(pcm)/2)/sampleRate
		if late > 1 {
			st.base = late
		}
	}
	if err := st.writer.Write(pcm); err != nil {
		return err
	}
	st.buffer = append(st.buffer, pcm...)
	st.totalSamples += int64(len(pcm) / 2)
	// hard cap ~4 hours of continuous audio per source
	const maxRecordSamples = int64(sampleRate) * 60 * 60 * 4
	if st.totalSamples > maxRecordSamples {
		return fmt.Errorf("%w: recording longer than 4 hours is not supported", ErrNotLive)
	}
	if have := int64(len(st.buffer) / 2); have > bufferSamples {
		dropSamples := have - bufferSamples
		dropBytes := int(dropSamples * 2)
		st.buffer = append([]byte(nil), st.buffer[dropBytes:]...)
		st.bufferStart += dropSamples
	}
	if st.mode == modeWS && st.wsNotify != nil {
		st.pendingPCM = append(st.pendingPCM, pcm...)
		select {
		case st.wsNotify <- struct{}{}:
		default:
		}
	} else {
		select {
		case st.notify <- struct{}{}:
		default:
		}
	}
	return nil
}

func (s *Session) startStreamLocked(source string) (*streamState, error) {
	dir, err := s.p.store.MeetingDir(s.id)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	file := "meeting-" + source + ".wav"
	writer, err := audio.NewWriter(filepath.Join(dir, file), audio.SampleRate)
	if err != nil {
		return nil, err
	}
	st := &streamState{
		source:     source,
		writer:     writer,
		file:       file,
		noiseFloor: 80,
		mode:       modeREST,
		notify:     make(chan struct{}, 1),
		closeCh:    make(chan struct{}),
		finished:   make(chan struct{}),
	}
	useWS := s.p.streamer != nil && s.p.streamer.StreamEnabled()
	if useWS {
		st.mode = modeWS
		st.wsNotify = make(chan struct{}, 1)
	}
	s.streams[source] = st
	if s.meeting.Recordings == nil {
		s.meeting.Recordings = map[string]string{}
	}
	s.meeting.Recordings[source] = file
	if err := s.p.store.Save(s.meeting); err != nil {
		delete(s.streams, source)
		delete(s.meeting.Recordings, source)
		_ = writer.Close()
		return nil, err
	}
	if useWS {
		go s.runStreamWS(st)
	} else {
		go s.runStream(st)
	}
	return st, nil
}

func (s *Session) streamBase(st *streamState) float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return st.base
}

func (s *Session) runStream(st *streamState) {
	defer close(st.finished)
	s.runRESTLoop(st)
}

type utteranceSpec struct {
	wav      []byte
	startSec float64
	endSec   float64
}

// frameRMS returns the root-mean-square amplitude of one 20ms frame.
func frameRMS(buffer []byte, bufferStart, startSample, endSample int64) float64 {
	from := (startSample - bufferStart) * 2
	to := (endSample - bufferStart) * 2
	if from < 0 {
		from = 0
	}
	if to > int64(len(buffer)) {
		to = int64(len(buffer))
	}
	if to-from < 2 {
		return 0
	}
	var sum float64
	n := 0
	for i := from; i+1 < to; i += 2 {
		sample := float64(int16(uint16(buffer[i]) | uint16(buffer[i+1])<<8))
		sum += sample * sample
		n++
	}
	if n == 0 {
		return 0
	}
	return math.Sqrt(sum / float64(n))
}

// takeUtterance scans new audio frames and returns the next complete spoken
// utterance (or, at stop, whatever speech is still open). Frames are consumed
// as they are scanned so the same audio is never transcribed twice.
func (s *Session) takeUtterance(st *streamState, final bool) (utteranceSpec, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for st.scanSample+frameSamples <= st.totalSamples {
		frameStart := st.scanSample
		frameEnd := frameStart + frameSamples
		rms := frameRMS(st.buffer, st.bufferStart, frameStart, frameEnd)
		st.scanSample = frameEnd

		threshold := st.noiseFloor*2.5 + 80
		if threshold < 180 {
			threshold = 180
		}
		voiced := rms >= threshold

		if !st.inSpeech {
			if !voiced {
				st.noiseFloor = st.noiseFloor*0.92 + rms*0.08
				if st.noiseFloor < 30 {
					st.noiseFloor = 30
				}
				continue
			}
			start := frameStart - leadPadSamples
			if start < st.committedEnd {
				start = st.committedEnd
			}
			if start < st.bufferStart {
				start = st.bufferStart
			}
			if start < 0 {
				start = 0
			}
			st.inSpeech = true
			st.speechStart = start
			st.lastVoiced = frameEnd
			st.voicedTotal = frameSamples
			st.silentFrames = 0
			continue
		}

		if voiced {
			st.lastVoiced = frameEnd
			st.voicedTotal += frameSamples
			st.silentFrames = 0
		} else {
			st.silentFrames++
		}

		if st.silentFrames >= endpointSilenceFrames {
			start := st.speechStart
			end := st.lastVoiced + trailPadSamples
			if end > st.totalSamples {
				end = st.totalSamples
			}
			voicedSamples := st.voicedTotal
			st.inSpeech = false
			st.silentFrames = 0
			st.voicedTotal = 0
			if end < start {
				end = start
			}
			st.committedEnd = end
			st.lastInterimSample = 0
			if voicedSamples >= minVoicedSamples && end > start {
				return s.copyUtteranceLocked(st, start, end), true
			}
			continue
		}

		if st.lastVoiced-st.speechStart >= maxUtteranceSamples {
			// A long monologue is split at the 7 second mark. The next chunk
			// starts exactly where this one ends, so no audio is repeated.
			start := st.speechStart
			end := st.lastVoiced
			if end > st.totalSamples {
				end = st.totalSamples
			}
			voicedSamples := st.voicedTotal
			st.committedEnd = end
			st.speechStart = end
			st.lastVoiced = end
			st.voicedTotal = 0
			st.silentFrames = 0
			st.lastInterimSample = 0
			if voicedSamples >= minVoicedSamples && end > start {
				return s.copyUtteranceLocked(st, start, end), true
			}
		}
	}

	if final && st.inSpeech {
		start := st.speechStart
		end := st.lastVoiced + trailPadSamples
		if end > st.totalSamples {
			end = st.totalSamples
		}
		voicedSamples := st.voicedTotal
		st.inSpeech = false
		st.silentFrames = 0
		st.voicedTotal = 0
		if end < start {
			end = start
		}
		st.committedEnd = end
		st.lastInterimSample = 0
		if voicedSamples >= minVoicedSamples && end > start {
			return s.copyUtteranceLocked(st, start, end), true
		}
	}
	return utteranceSpec{}, false
}

// takeInterim copies the speech heard so far in the open utterance when enough
// new audio has arrived for another live preview.
func (s *Session) takeInterim(st *streamState) (utteranceSpec, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !st.inSpeech {
		return utteranceSpec{}, false
	}
	if st.lastVoiced-st.speechStart < previewMinVoiced {
		return utteranceSpec{}, false
	}
	if st.totalSamples-st.lastInterimSample < previewStepSamples {
		return utteranceSpec{}, false
	}
	if st.speechStart >= st.totalSamples {
		return utteranceSpec{}, false
	}
	st.lastInterimSample = st.totalSamples
	return s.copyUtteranceLocked(st, st.speechStart, st.totalSamples), true
}

func (s *Session) copyUtteranceLocked(st *streamState, start, end int64) utteranceSpec {
	if start < st.bufferStart {
		start = st.bufferStart
	}
	if end > st.totalSamples {
		end = st.totalSamples
	}
	from := (start - st.bufferStart) * 2
	to := (end - st.bufferStart) * 2
	if from < 0 {
		from = 0
	}
	if to > int64(len(st.buffer)) {
		to = int64(len(st.buffer))
	}
	if to <= from {
		return utteranceSpec{}
	}
	pcm := append([]byte(nil), st.buffer[from:to]...)
	return utteranceSpec{
		wav:      audio.WrapPCM(pcm, sampleRate),
		startSec: float64(start) / sampleRate,
		endSec:   float64(end) / sampleRate,
	}
}

func (s *Session) drainStream(st *streamState, final bool) {
	if s.p.asr == nil {
		return
	}
	for {
		utt, ok := s.takeUtterance(st, final)
		base := s.streamBase(st)
		if ok {
			if len(utt.wav) == 0 {
				continue
			}
			tr, err := s.p.asr.Transcribe(s.ctx, utt.wav)
			if err != nil {
				if s.ctx.Err() != nil {
					return
				}
				s.p.logf("live transcription for %s failed: %v", sourceLabel(st.source), err)
				s.addWarning("asr-"+st.source, fmt.Sprintf("Live transcription for %s is unavailable: %v", sourceLabel(st.source), err))
				continue
			}
			segs := transcriptSegments(tr, st.source, base+utt.startSec, base+utt.endSec, 0)
			// REST requests number speakers from scratch each time, so
			// letters would not stay with the same person.
			if st.source == SourceTab {
				for i := range segs {
					segs[i].Speaker = "Others"
				}
			}
			s.commitSegments(st.source, segs)
			continue
		}
		if final {
			s.clearInterim(st.source)
			return
		}
		if !s.p.preview {
			return
		}
		snap, ok := s.takeInterim(st)
		if !ok {
			return
		}
		tr, err := s.p.asr.Transcribe(s.ctx, snap.wav)
		if err != nil {
			if s.ctx.Err() != nil {
				return
			}
			// A failed preview is not fatal; the final utterance still runs.
			continue
		}
		segs := transcriptSegments(tr, st.source, base+snap.startSec, base+snap.endSec, 0)
		if len(segs) == 0 {
			continue
		}
		texts := make([]string, 0, len(segs))
		for _, seg := range segs {
			if t := strings.TrimSpace(seg.Text); t != "" {
				if len(texts) > 0 && needsSpace(texts[len(texts)-1], t) {
					texts[len(texts)-1] += " "
				}
				texts = append(texts, t)
			}
		}
		if len(texts) == 0 {
			continue
		}
		text := strings.Join(strings.Fields(strings.Join(texts, "")), " ")
		if !isPlausiblePreview(text) {
			// rest previews re-transcribe a short, still-growing clip and
			// deepgram sometimes hallucinates filler; drop those.
			continue
		}
		// skip mic previews that are just the call audio leaking into the mic
		if st.source == SourceMic && s.micEchoesTab(text, segs[0].Start) {
			continue
		}
		s.setInterim(st.source, meetings.Interim{
			Speaker: speakerLabel(st.source, nil, 1),
			Start:   segs[0].Start,
			Text:    text,
		})
	}
}

func (s *Session) micEchoesTab(text string, start float64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	norm := normalizeTranscript(text)
	if norm == "" {
		return false
	}
	if tab, ok := s.interim[SourceTab]; ok {
		if textEchoScore(norm, normalizeTranscript(tab.Text)) >= 0.4 {
			return true
		}
	}
	probe := meetings.Segment{Source: SourceMic, Speaker: "You", Start: start, End: start + 8, Text: text}
	return isMicBleed(probe, s.meeting.Segments)
}

func (s *Session) addWarning(key, message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.addWarningLocked(key, message)
}

func (s *Session) addWarningLocked(key, message string) {
	if s.warningSeen[key] {
		return
	}
	s.warningSeen[key] = true
	s.meeting.Warnings = dedupeStrings(append(s.meeting.Warnings, message))
	_ = s.p.store.Save(s.meeting)
}

func (s *Session) stop() (*meetings.Meeting, error) {
	s.life.Lock()
	defer s.life.Unlock()

	s.mu.Lock()
	if s.stopped {
		m := cloneMeeting(s.meeting)
		s.mu.Unlock()
		return m, nil
	}
	s.stopped = true
	streams := make([]*streamState, 0, len(s.streams))
	for _, st := range s.streams {
		streams = append(streams, st)
	}
	s.mu.Unlock()

	for _, st := range streams {
		close(st.closeCh)
	}
	for _, st := range streams {
		<-st.finished
	}

	s.mu.Lock()
	s.interim = map[string]meetings.Interim{}
	for _, st := range streams {
		if err := st.writer.Close(); err != nil {
			s.addWarningLocked("close-"+st.source, fmt.Sprintf("Could not finish the %s recording file: %v", sourceLabel(st.source), err))
		}
	}
	now := time.Now().UTC()
	s.meeting.EndedAt = &now
	s.meeting.Status = meetings.StatusProcessing
	if err := s.p.store.Save(s.meeting); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	m := cloneMeeting(s.meeting)
	s.mu.Unlock()

	s.cancel()
	return m, nil
}

func cloneMeeting(m *meetings.Meeting) *meetings.Meeting {
	if m == nil {
		return nil
	}
	out := *m
	if m.EndedAt != nil {
		t := *m.EndedAt
		out.EndedAt = &t
	}
	out.Segments = append([]meetings.Segment(nil), m.Segments...)
	out.Questions = append([]meetings.Question(nil), m.Questions...)
	for i := range out.Questions {
		out.Questions[i].Sources = append([]string(nil), m.Questions[i].Sources...)
	}
	out.Analysis.Decisions = append([]meetings.Decision(nil), m.Analysis.Decisions...)
	out.Analysis.ActionItems = append([]meetings.ActionItem(nil), m.Analysis.ActionItems...)
	out.Analysis.Unanswered = append([]string(nil), m.Analysis.Unanswered...)
	if m.Analysis.GeneratedAt != nil {
		t := *m.Analysis.GeneratedAt
		out.Analysis.GeneratedAt = &t
	}
	if m.Recap.DraftUpdatedAt != nil {
		t := *m.Recap.DraftUpdatedAt
		out.Recap.DraftUpdatedAt = &t
	}
	if m.Recap.SentAt != nil {
		t := *m.Recap.SentAt
		out.Recap.SentAt = &t
	}
	out.Recordings = make(map[string]string, len(m.Recordings))
	for k, v := range m.Recordings {
		out.Recordings[k] = v
	}
	out.Archive = append(out.Archive[:0:0], m.Archive...)
	out.Warnings = append([]string(nil), m.Warnings...)
	if m.Interim != nil {
		out.Interim = make(map[string]meetings.Interim, len(m.Interim))
		for k, v := range m.Interim {
			out.Interim[k] = v
		}
	}
	return &out
}

func compact(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > max {
		s = strings.TrimSpace(s[:max]) + "..."
	}
	return s
}

// isPlausiblePreview rejects very short or filler-only preview hypotheses that
// appear when REST previews transcribe an incomplete utterance.
func isPlausiblePreview(text string) bool {
	cleaned := strings.ToLower(strings.TrimSpace(text))
	cleaned = strings.Trim(cleaned, " .,!?;:\"'")
	if cleaned == "" {
		return false
	}
	if len([]rune(cleaned)) < 2 {
		return false
	}
	switch cleaned {
	case "you", "thank you", "thanks", "thank you for watching", "thanks for watching",
		"thank you for joining", "thanks for joining", "bye", "bye bye", "goodbye",
		"okay", "ok", "yeah", "yes", "no", "mm", "hmm", "uh", "um", "uh huh",
		"mm hmm", "so", "and", "the", "a", "i":
		return false
	}
	return true
}
