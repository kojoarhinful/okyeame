package connectors

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"strings"
)

type FiledFile struct {
	Provider string `json:"provider"`
	ID       string `json:"id,omitempty"`
	Name     string `json:"name"`
	URL      string `json:"url,omitempty"`
}

type Box struct {
	gw       *Gateway
	folderID string
}

func NewBox(gw *Gateway) *Box {
	folder := strings.TrimSpace(os.Getenv("BOX_FOLDER_ID"))
	if folder == "" {
		folder = "0"
	}
	return &Box{gw: gw, folderID: folder}
}

func (b *Box) Connected(ctx context.Context) bool {
	return b != nil && b.gw != nil && b.gw.Connected(ctx, "box")
}

// boxDirectUploadMax is the Box direct-upload limit (50 MiB).
const boxDirectUploadMax = 50 << 20

// Upload stores a file in the configured Box folder (0 is the root folder).
// Files larger than 50 MiB are rejected with a clear error so long meetings
// do not silently fail after a long timeout.
func (b *Box) Upload(ctx context.Context, filename string, data []byte) (*FiledFile, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("cannot upload an empty file to Box")
	}
	if len(data) > boxDirectUploadMax {
		return nil, fmt.Errorf("file %s is %d bytes; Box direct upload is limited to 50 MiB (about 27 minutes of mono 16 kHz audio). keep a local copy only", filename, len(data))
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	attrs, err := json.Marshal(map[string]any{
		"name":   filename,
		"parent": map[string]string{"id": b.folderID},
	})
	if err != nil {
		return nil, err
	}
	attrHeader := textproto.MIMEHeader{}
	attrHeader.Set("Content-Disposition", `form-data; name="attributes"`)
	attrHeader.Set("Content-Type", "application/json")
	part, err := mw.CreatePart(attrHeader)
	if err != nil {
		return nil, err
	}
	if _, err := part.Write(attrs); err != nil {
		return nil, err
	}
	filePart, err := mw.CreateFormFile("file", filename)
	if err != nil {
		return nil, err
	}
	if _, err := filePart.Write(data); err != nil {
		return nil, err
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	resp, err := b.gw.Do(ctx, "box", http.MethodPost, "/2.0/files/content", mw.FormDataContentType(), body.Bytes(), map[string]string{
		"Accept": "application/json",
	})
	if err != nil {
		return nil, err
	}
	var out struct {
		Entries []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return nil, fmt.Errorf("Box returned unexpected JSON: %w", err)
	}
	if len(out.Entries) == 0 {
		return nil, fmt.Errorf("Box did not return a file entry")
	}
	return &FiledFile{
		Provider: "box",
		ID:       out.Entries[0].ID,
		Name:     out.Entries[0].Name,
		URL:      "https://app.box.com/file/" + out.Entries[0].ID,
	}, nil
}

// Delete removes a file by id from Box.
func (b *Box) Delete(ctx context.Context, fileID string) error {
	if b == nil || strings.TrimSpace(fileID) == "" {
		return nil
	}
	if !b.Connected(ctx) {
		return ErrNotConnected
	}
	_, err := b.gw.Do(ctx, "box", http.MethodDelete, "/2.0/files/"+fileID, "", nil, map[string]string{
		"Accept": "application/json",
	})
	return err
}
