package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

type Telegram struct {
	base   string
	client *http.Client
}

type Update struct {
	ID      int64 `json:"update_id"`
	Message *struct {
		Text string `json:"text"`
		Chat struct {
			ID int64 `json:"id"`
		} `json:"chat"`
	} `json:"message"`
}

type APIError struct {
	Code        int
	Description string
	RetryAfter  int
}

func (e *APIError) Error() string {
	return fmt.Sprintf("telegram: %d %s", e.Code, e.Description)
}

func NewTelegram(token string) *Telegram {
	return &Telegram{
		base:   "https://api.telegram.org/bot" + token,
		client: &http.Client{Timeout: 70 * time.Second},
	}
}

func (t *Telegram) call(ctx context.Context, method string, params, result any) error {
	body, err := json.Marshal(params)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.base+"/"+method, bytes.NewReader(body))
	if err != nil {
		return errors.New("telegram: invalid request URL")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.client.Do(req)
	if err != nil {
		// url.Error prints the request URL, which contains the bot token.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("telegram %s: %w", method, err)
	}
	defer resp.Body.Close()
	var r struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		ErrorCode   int             `json:"error_code"`
		Description string          `json:"description"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return fmt.Errorf("telegram %s: HTTP %d: %w", method, resp.StatusCode, err)
	}
	if !r.OK {
		return &APIError{r.ErrorCode, r.Description, r.Parameters.RetryAfter}
	}
	if result == nil {
		return nil
	}
	return json.Unmarshal(r.Result, result)
}

func (t *Telegram) Updates(ctx context.Context, offset int64) ([]Update, error) {
	var updates []Update
	err := t.call(ctx, "getUpdates", map[string]any{
		"offset": offset, "timeout": 50, "allowed_updates": []string{"message"},
	}, &updates)
	return updates, err
}

func (t *Telegram) Send(ctx context.Context, chatID int64, text string, preview bool) error {
	params := map[string]any{
		"chat_id": chatID, "text": truncate(text, 4000),
		"link_preview_options": map[string]any{"is_disabled": !preview},
	}
	for attempt := 0; ; attempt++ {
		err := t.call(ctx, "sendMessage", params, nil)
		var ae *APIError
		if attempt == 3 || !errors.As(err, &ae) || ae.RetryAfter == 0 {
			return err
		}
		if !sleep(ctx, time.Duration(ae.RetryAfter)*time.Second) {
			return ctx.Err()
		}
	}
}

func (t *Telegram) SetCommands(ctx context.Context) error {
	return t.call(ctx, "setMyCommands", map[string]any{"commands": []map[string]string{
		{"command": "add", "description": "Follow a site: /add https://example.com/blog"},
		{"command": "list", "description": "Show followed sites"},
		{"command": "remove", "description": "Stop following a site: /remove 3"},
		{"command": "check", "description": "Check all sites now"},
		{"command": "help", "description": "Show help"},
	}}, nil)
}

func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
