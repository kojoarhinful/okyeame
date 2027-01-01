package connectors

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
)

type AgentMail struct {
	gw    *Gateway
	Inbox string
}

type AgentMailSendResult struct {
	MessageID string `json:"message_id"`
	ThreadID  string `json:"thread_id"`
}

func NewAgentMail(gw *Gateway) *AgentMail {
	return &AgentMail{gw: gw, Inbox: strings.TrimSpace(os.Getenv("AGENTMAIL_INBOX"))}
}

func (a *AgentMail) Connected(ctx context.Context) bool {
	if a == nil || a.gw == nil || a.Inbox == "" {
		return false
	}
	return a.gw.Connected(ctx, "agentmail")
}

func (a *AgentMail) Send(ctx context.Context, to, subject, text string) (*AgentMailSendResult, error) {
	if a == nil || a.Inbox == "" {
		return nil, fmt.Errorf("AGENTMAIL_INBOX is not configured")
	}
	to = strings.TrimSpace(to)
	if to == "" {
		return nil, fmt.Errorf("recap recipient is empty")
	}
	payload := map[string]any{
		"to":      []string{to},
		"subject": subject,
		"text":    text,
	}
	path := "/v0/inboxes/" + url.PathEscape(a.Inbox) + "/messages/send"
	var out AgentMailSendResult
	if err := a.gw.DoJSON(ctx, "agentmail", http.MethodPost, path, nil, payload, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
