package connectors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
)

type Word struct {
	Word       string  `json:"word"`
	Punctuated string  `json:"punctuated_word"`
	Start      float64 `json:"start"`
	End        float64 `json:"end"`
	Speaker    *int    `json:"speaker,omitempty"`
}

type Transcript struct {
	Text  string `json:"text"`
	Words []Word `json:"words,omitempty"`
}

// Deepgram calls Deepgram's prerecorded speech recognition and text-to-speech
// APIs through the Sprites gateway. Okyeame feeds it short rolling WAV windows
// to produce a live transcript while keeping every request inside the gateway.
type Deepgram struct {
	gw       *Gateway
	model    string
	ttsModel string
	language string
	keyterms []string
	apiKey   string
	wsURL    string
}

func NewDeepgram(gw *Gateway) *Deepgram {
	return &Deepgram{
		gw:       gw,
		model:    envOr("DEEPGRAM_MODEL", "nova-3"),
		ttsModel: envOr("DEEPGRAM_TTS_MODEL", "aura-2-thalia-en"),
		language: envOr("DEEPGRAM_LANGUAGE", "en"),
		keyterms: splitTerms(os.Getenv("DEEPGRAM_KEYTERMS")),
		apiKey:   envStreamKey(),
		wsURL:    strings.TrimSpace(os.Getenv("DEEPGRAM_WS_URL")),
	}
}

func splitTerms(raw string) []string {
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		term := strings.TrimSpace(part)
		if term == "" || seen[strings.ToLower(term)] {
			continue
		}
		seen[strings.ToLower(term)] = true
		out = append(out, term)
	}
	return out
}

func (d *Deepgram) Connected(ctx context.Context) bool {
	return d != nil && d.gw != nil && d.gw.Connected(ctx, "deepgram")
}

// Transcribe sends a self-contained WAV file to Deepgram and returns words,
// timestamps, and speaker numbers when Deepgram provides them.
func (d *Deepgram) Transcribe(ctx context.Context, wav []byte) (*Transcript, error) {
	if len(wav) == 0 {
		return nil, errors.New("empty audio")
	}
	q := url.Values{}
	q.Set("model", d.model)
	q.Set("smart_format", "true")
	q.Set("punctuate", "true")
	q.Set("diarize", "true")
	q.Set("filler_words", "false")
	if d.language != "" && d.language != "auto" {
		q.Set("language", d.language)
	}
	for _, term := range d.keyterms {
		q.Add("keyterm", term)
	}
	resp, err := d.gw.Do(ctx, "deepgram", http.MethodPost, "/v1/listen?"+q.Encode(), "audio/wav", wav, map[string]string{
		"Accept": "application/json",
	})
	if err != nil {
		return nil, err
	}
	var out struct {
		Results struct {
			Channels []struct {
				Alternatives []struct {
					Transcript string `json:"transcript"`
					Words      []Word `json:"words"`
				} `json:"alternatives"`
			} `json:"channels"`
		} `json:"results"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return nil, fmt.Errorf("Deepgram returned unexpected JSON: %w", err)
	}
	tr := &Transcript{}
	if len(out.Results.Channels) > 0 && len(out.Results.Channels[0].Alternatives) > 0 {
		alt := out.Results.Channels[0].Alternatives[0]
		tr.Text = strings.TrimSpace(alt.Transcript)
		tr.Words = alt.Words
	}
	return tr, nil
}

// Speak turns text into speech. Deepgram returns audio bytes, usually MP3.
func (d *Deepgram) Speak(ctx context.Context, text string) ([]byte, string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, "", errors.New("nothing to speak")
	}
	q := url.Values{}
	q.Set("model", d.ttsModel)
	payload, err := json.Marshal(map[string]any{"text": text})
	if err != nil {
		return nil, "", err
	}
	resp, err := d.gw.Do(ctx, "deepgram", http.MethodPost, "/v1/speak?"+q.Encode(), "application/json", payload, nil)
	if err != nil {
		return nil, "", err
	}
	if len(resp.Body) == 0 {
		return nil, "", errors.New("Deepgram returned empty speech audio")
	}
	mime := strings.TrimSpace(strings.Split(resp.ContentType, ";")[0])
	if mime == "" {
		mime = "audio/mpeg"
	}
	return resp.Body, mime, nil
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
