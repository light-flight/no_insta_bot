package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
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

// Telegram clears the action on the next message or after five seconds.
func (b bot) startUploadStatus(parent context.Context, chat int64) func() {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		timer := time.NewTimer(500 * time.Millisecond)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			timer.Reset(4 * time.Second)
			request, stop := context.WithTimeout(ctx, 2*time.Second)
			_, err := b.call(request, "sendChatAction", map[string]any{
				"chat_id": chat, "action": "upload_video",
			})
			stop()
			if err != nil {
				return // Status is optional, even if Telegram rate-limits it.
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func (b bot) sendVideo(ctx context.Context, chat int64, clip reel, video *http.Response) error {
	// Peek leaves all MP4 bytes in the stream. Prefer the selected file's
	// display size over the original upload's resolution from Instagram.
	const probe = 64 << 10
	stream := bufio.NewReaderSize(video.Body, probe)
	prefix, err := stream.Peek(min(probe, int(video.ContentLength)))
	if err != nil {
		return unavailable
	}
	width, height, seconds := mp4Metadata(prefix)
	if width <= 0 || height <= 0 {
		width, height = clip.Width, clip.Height
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	if err := w.WriteField("chat_id", strconv.FormatInt(chat, 10)); err != nil {
		return err
	}
	if err := w.WriteField("supports_streaming", "true"); err != nil {
		return err
	}
	if width > 0 && height > 0 {
		if err := w.WriteField("width", strconv.Itoa(width)); err != nil {
			return err
		}
		if err := w.WriteField("height", strconv.Itoa(height)); err != nil {
			return err
		}
	}
	if seconds > 0 {
		if err := w.WriteField("duration", strconv.Itoa(seconds)); err != nil {
			return err
		}
	}
	_, err = w.CreatePart(textproto.MIMEHeader{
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
	body := io.MultiReader(bytes.NewReader(buf.Bytes()[:split]), stream, bytes.NewReader(buf.Bytes()[split:]))
	result, err := b.request(ctx, "sendVideo", w.FormDataContentType(), body, int64(buf.Len())+video.ContentLength)
	if err != nil {
		return err
	}
	var sent struct{ Video struct{ Width, Height int } }
	if json.Unmarshal(result.Result, &sent) == nil && sent.Video.Width > 0 {
		log.Printf("Video size: requested %dx%d, Telegram %dx%d", width, height, sent.Video.Width, sent.Video.Height)
	}
	return nil
}
