package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strconv"
	"time"
)

// Telegram embeds the bot token in the URL. Never return or log raw HTTP errors.
var client = &http.Client{
	Timeout:       75 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type bot struct{ api string }
type update struct {
	ID      int64 `json:"update_id"`
	Message struct {
		Chat struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		} `json:"chat"`
		Text    string `json:"text"`
		Caption string `json:"caption"`
	} `json:"message"`
}

type reply struct {
	OK         bool            `json:"ok"`
	Result     json.RawMessage `json:"result"`
	Parameters struct {
		Retry int `json:"retry_after"`
	} `json:"parameters"`
}

func (b bot) request(ctx context.Context, method, contentType string, body io.Reader, size int64) (reply, error) {
	var result reply
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.api+method, body)
	if err != nil {
		return result, errors.New("invalid request")
	}
	req.Header.Set("Content-Type", contentType)
	req.ContentLength = size
	resp, err := client.Do(req)
	if err != nil {
		return result, errors.New("Telegram connection failed")
	}
	defer resp.Body.Close()
	err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&result)
	if err != nil || resp.StatusCode != 200 || !result.OK {
		return result, fmt.Errorf("Telegram %s failed (HTTP %d)", method, resp.StatusCode)
	}
	return result, nil
}

func (b bot) call(ctx context.Context, method string, fields map[string]any) (reply, error) {
	data, err := json.Marshal(fields)
	if err != nil {
		return reply{}, err
	}
	return b.request(ctx, method, "application/json", bytes.NewReader(data), int64(len(data)))
}

func (b bot) sendVideo(ctx context.Context, chat int64, video *http.Response) error {
	// Buffer only the multipart framing. Knowing the exact length lets us
	// forward the CDN body as it arrives, without a file or a copy goroutine.
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	if err := w.WriteField("chat_id", strconv.FormatInt(chat, 10)); err != nil {
		return err
	}
	if err := w.WriteField("supports_streaming", "true"); err != nil {
		return err
	}
	_, err := w.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="video"; filename="reel.mp4"`},
		"Content-Type":        {"video/mp4"},
	})
	if err != nil {
		return err
	}
	split := buf.Len()
	if err := w.Close(); err != nil {
		return err
	}
	body := io.MultiReader(bytes.NewReader(buf.Bytes()[:split]), video.Body, bytes.NewReader(buf.Bytes()[split:]))
	_, err = b.request(ctx, "sendVideo", w.FormDataContentType(), body, int64(buf.Len())+video.ContentLength)
	return err
}
