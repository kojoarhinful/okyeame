package connectors

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type PineconeRecord struct {
	ID     string         `json:"_id"`
	Text   string         `json:"chunk_text"`
	Fields map[string]any `json:"-"`
}

type PineconeHit struct {
	ID        string  `json:"id"`
	Score     float64 `json:"score"`
	Text      string  `json:"text"`
	MeetingID string  `json:"meeting_id"`
	Title     string  `json:"title"`
	Date      string  `json:"date"`
}

type Pinecone struct {
	gw         *Gateway
	namespace  string
	apiVersion string
}

func NewPinecone(gw *Gateway) *Pinecone {
	return &Pinecone{
		gw:         gw,
		namespace:  envOr("PINECONE_NAMESPACE", "okyeame"),
		apiVersion: envOr("PINECONE_API_VERSION", "2025-10"),
	}
}

func (p *Pinecone) Connected(ctx context.Context) bool {
	return p != nil && p.gw != nil && p.gw.Connected(ctx, "pinecone")
}

// Upsert writes text records to an integrated-embedding index namespace.
// The index's field_map must map its text field to "chunk_text".
func (p *Pinecone) Upsert(ctx context.Context, records []PineconeRecord) error {
	if len(records) == 0 {
		return nil
	}
	var lines bytes.Buffer
	for _, r := range records {
		doc := map[string]any{"_id": r.ID, "chunk_text": r.Text}
		for k, v := range r.Fields {
			if k == "_id" || k == "chunk_text" {
				continue
			}
			doc[k] = v
		}
		raw, err := json.Marshal(doc)
		if err != nil {
			return err
		}
		lines.Write(raw)
		lines.WriteByte('\n')
	}
	path := "/records/namespaces/" + url.PathEscape(p.namespace) + "/upsert"
	callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	_, err := p.gw.Do(callCtx, "pinecone", http.MethodPost, path, "application/x-ndjson", lines.Bytes(), map[string]string{
		"X-Pinecone-Api-Version": p.apiVersion,
		"Accept":                 "application/json",
	})
	return err
}

func (p *Pinecone) Search(ctx context.Context, query string, limit int) ([]PineconeHit, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 4
	}
	path := "/records/namespaces/" + url.PathEscape(p.namespace) + "/search"
	payload := map[string]any{
		"query": map[string]any{
			"inputs": map[string]string{"text": query},
			"top_k":  limit,
		},
		"fields": []string{"chunk_text", "text", "meeting_id", "title", "date"},
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var doc struct {
		Result struct {
			Hits []struct {
				ID     string         `json:"id"`
				Score  float64        `json:"_score"`
				Fields map[string]any `json:"fields"`
			} `json:"hits"`
		} `json:"result"`
		Matches []struct {
			ID       string         `json:"id"`
			Score    float64        `json:"score"`
			Metadata map[string]any `json:"metadata"`
		} `json:"matches"`
	}
	headers := map[string]string{
		"X-Pinecone-Api-Version": p.apiVersion,
	}
	if err := p.gw.DoJSON(callCtx, "pinecone", http.MethodPost, path, headers, payload, &doc); err != nil {
		return nil, err
	}
	var out []PineconeHit
	for _, h := range doc.Result.Hits {
		out = append(out, PineconeHit{
			ID:        h.ID,
			Score:     h.Score,
			Text:      scanField(h.Fields, "chunk_text", "text", "snippet", "content"),
			MeetingID: scanField(h.Fields, "meeting_id"),
			Title:     scanField(h.Fields, "title"),
			Date:      scanField(h.Fields, "date"),
		})
	}
	for _, m := range doc.Matches {
		out = append(out, PineconeHit{
			ID:        m.ID,
			Score:     m.Score,
			Text:      scanField(m.Metadata, "chunk_text", "text", "snippet", "content"),
			MeetingID: scanField(m.Metadata, "meeting_id"),
			Title:     scanField(m.Metadata, "title"),
			Date:      scanField(m.Metadata, "date"),
		})
	}
	return out, nil
}

func scanField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return s
			}
		}
	}
	return ""
}

// DeleteByMeeting removes records previously upserted for a meeting id.
// Uses a metadata filter on meeting_id when the index supports it.
func (p *Pinecone) DeleteByMeeting(ctx context.Context, meetingID string) error {
	if p == nil || meetingID == "" {
		return nil
	}
	if !p.Connected(ctx) {
		return ErrNotConnected
	}
	payload, err := json.Marshal(map[string]any{
		"filter": map[string]any{"meeting_id": map[string]any{"$eq": meetingID}},
	})
	if err != nil {
		return err
	}
	path := "/records/namespaces/" + url.PathEscape(p.namespace) + "/delete"
	_, err = p.gw.Do(ctx, "pinecone", http.MethodPost, path, "application/json", payload, map[string]string{
		"Accept": "application/json",
	})
	return err
}
