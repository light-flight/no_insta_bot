package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestShortcode(t *testing.T) {
	for text, want := range map[string]string{
		"https://www.instagram.com/reel/Ab_c-d1234/?igsh=abc": "Ab_c-d1234",
		"Смотри! https://instagram.com/reels/ABcd1234":        "ABcd1234",
		"instagram.com/author/reel/abcd_123":                  "abcd_123",
		"https://www.instagram.com/p/ABCDEF/?a=b":             "ABCDEF",
		"https://fakeinstagram.com/reel/ab_cdef":              "",
		"https://instagram.com.evil.example/reel/abcdef":      "",
		"https://www.instagram.com/reel/../../example":        "",
		"https://www.instagram.com/reel/abc%20xyz":            "",
		"https://example.org/instagram.com/reel/ABCDEF":       "",
	} {
		got, err := shortcode(context.Background(), text)
		if got != want || (err != nil) != (want == "") {
			t.Errorf("%q: got %q (%v)", text, got, err)
		}
	}
}

func TestCDN(t *testing.T) {
	for _, raw := range []string{
		"http://video.cdninstagram.com/r.mp4", "https://127.0.0.1/v.mp4",
		"https://cdninstagram.com.example.org/video.mp4", "https://user@a.fbcdn.net/v.mp4",
		"https://a.fbcdn.net:8443/v.mp4", "https://a.fbcdn.net/photo.jpeg",
	} {
		if cdnURL(raw) {
			t.Errorf("accepted %q", raw)
		}
	}
}

const post = `"xig_polaris_media":{"code":"Abcde","if_not_gated_logged_out":{"code":"Abcde","media_type":2,
"original_width":1080,"original_height":1920,
"video_versions":[{"url":"https://example.org/v.mp4"},{"url":"https:\/\/a.cdninstagram.com\/v.mp4?a=b\u0026c=d"}]}}`
const direct = "https://a.cdninstagram.com/v.mp4?a=b&c=d"

func TestExtract(t *testing.T) {
	other := strings.ReplaceAll(post, "Abcde", "Other")
	if _, err := extract(strings.NewReader(other), "Abcde"); err == nil {
		t.Fatal("unrelated video")
	}
	data := other + "</script><script>" + post + "</script>"
	if got, err := extract(strings.NewReader(data), "Abcde"); err != nil || got != (reel{direct, 1080, 1920}) {
		t.Fatalf("got %+v (%v)", got, err)
	}
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func mock(t *testing.T, f transport) {
	old := client.Transport
	client.Transport = f
	t.Cleanup(func() { client.Transport = old })
}

func response(kind, data string) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {kind}}, ContentLength: int64(len(data)), Body: io.NopCloser(strings.NewReader(data))}
}

// Check the actual outgoing multipart stream including its declared size.
func TestForward(t *testing.T) {
	video := string(testMovie(720, 1280, 0, false)) + strings.Repeat("data", 20000)
	sent := false
	mock(t, func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case "https://api.example/sendChatAction":
			t.Error("fast upload should not show a status")
			return response("application/json", `{"ok":true,"result":true}`), nil
		case "https://www.instagram.com/share/reel/Share123/":
			resp := response("text/html", "")
			resp.StatusCode = 302
			resp.Header.Set("Location", "https://www.instagram.com/reel/Abcde/?tracking=1")
			return resp, nil
		case "https://www.instagram.com/p/Abcde/":
			return response("text/html", post), nil
		case direct:
			return response("video/mp4", video), nil
		case "https://api.example/sendVideo":
			data, err := io.ReadAll(r.Body)
			if err != nil || int64(len(data)) != r.ContentLength {
				t.Fatal("wrong content length")
			}
			_, p, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil {
				t.Fatal(err)
			}
			form, err := multipart.NewReader(bytes.NewReader(data), p["boundary"]).ReadForm(1024)
			if err != nil {
				t.Fatal(err)
			}
			defer form.RemoveAll()
			if len(form.Value) != 5 || form.Value["chat_id"][0] != "123" || form.Value["supports_streaming"][0] != "true" {
				t.Fatal(form.Value)
			}
			if form.Value["width"][0] != "720" || form.Value["height"][0] != "1280" || form.Value["duration"][0] != "73" {
				t.Fatal(form.Value)
			}
			part := form.File["video"][0]
			f, err := part.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			got, err := io.ReadAll(f)
			if err != nil || string(got) != video || part.Header.Get("Content-Type") != "video/mp4" {
				t.Fatal("wrong video")
			}
			sent = true
			return response("application/json", `{"ok":true,"result":{}}`), nil
		}
		return nil, fmt.Errorf("unexpected request %s", r.URL)
	})
	err := (bot{"https://api.example/"}).forward(context.Background(), 123, "https://instagram.com/share/reel/Share123/")
	if err != nil || !sent {
		t.Fatal("forward failed", err)
	}
}

func TestUploadStatusDuringSlowForward(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	start := time.Now()
	var actions []time.Duration
	refreshed := make(chan struct{})
	stopped := make(chan struct{})
	mock(t, func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/p/Abcde/":
			return response("text/html", post), nil
		case "/v.mp4":
			return response("video/mp4", "test video content"), nil
		case "/sendVideo":
			select {
			case <-refreshed:
				return response("application/json", `{"ok":true,"result":{}}`), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		case "/sendChatAction":
			var fields struct {
				Chat   int64  `json:"chat_id"`
				Action string `json:"action"`
			}
			if json.NewDecoder(r.Body).Decode(&fields) != nil || fields.Chat != 123 || fields.Action != "upload_video" {
				t.Errorf("unexpected action: %+v", fields)
			}
			actions = append(actions, time.Since(start))
			if len(actions) == 2 {
				close(refreshed)
				<-r.Context().Done()
				close(stopped)
				return nil, r.Context().Err()
			}
			return response("application/json", `{"ok":true,"result":true}`), nil
		default:
			return nil, fmt.Errorf("unexpected request %s", r.URL)
		}
	})
	b := bot{"https://api.example/"}
	if err := b.forward(ctx, 123, "https://instagram.com/reel/Abcde/"); err != nil {
		t.Fatal(err)
	}
	if len(actions) != 2 || actions[0] < 500*time.Millisecond || actions[1]-actions[0] < 3900*time.Millisecond {
		t.Fatalf("unexpected action timing: %v", actions)
	}
	select {
	case <-stopped:
	default:
		t.Fatal("status request still running after upload")
	}
}

func TestUploadStatusStopsOnLookupFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	started := make(chan struct{})
	mock(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/sendChatAction" {
			close(started)
			<-r.Context().Done()
			if r.Context().Err() != context.Canceled {
				t.Error("expected cancellation on lookup failure")
			}
			return nil, r.Context().Err()
		}
		select {
		case <-started:
			return response("text/html", "unavailable"), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	if err := (bot{"https://api.example/"}).forward(ctx, 123, "https://instagram.com/reel/Abcde/"); err != unavailable || ctx.Err() != nil {
		t.Fatalf("unexpected result: %v, %v", err, ctx.Err())
	}
}

func TestRejectInvalidResponses(t *testing.T) {
	for _, tc := range []struct {
		status int
		size   int64
		kind   string
	}{
		{302, 100, "video/mp4"}, {200, maxVideo + 1, "video/mp4"}, {200, -1, "video/mp4"}, {200, 200, "text/html"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			mock(t, func(r *http.Request) (*http.Response, error) {
				resp := response(tc.kind, "bad")
				resp.StatusCode = tc.status
				resp.ContentLength = tc.size
				resp.Header.Set("Location", "https://example.org")
				return resp, nil
			})
			if _, err := openVideo(context.Background(), direct); err == nil {
				t.Fatal("accepted invalid media")
			}
		})
	}
}

func TestTelegramErrorIsRedacted(t *testing.T) {
	mock(t, func(r *http.Request) (*http.Response, error) { return nil, fmt.Errorf("failed: %s", r.URL) })
	_, err := (bot{"https://api.example/private/"}).call(context.Background(), "getMe", nil)
	if err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal("unsafe error")
	}
}

func TestRateLimits(t *testing.T) {
	var w window
	start := time.Unix(0, 0)
	for i := range perUserHour {
		now := start.Add(time.Duration(i/perUserMinute) * time.Minute)
		if w.admit(1, now) != serve {
			t.Fatal("too early", i)
		}
		if i == perUserMinute-1 {
			if w.admit(1, now) != warnMinute || w.admit(1, now) != drop || w.admit(2, now) != serve {
				t.Fatal("minute limit")
			}
		}
	}
	now := start.Add(10 * time.Minute)
	if w.admit(1, now) != warnHour || w.admit(1, now) != drop {
		t.Fatal("hour limit")
	}
	if w.admit(1, start.Add(time.Hour)) != serve {
		t.Fatal("hour did not expire")
	}
}

func TestGlobalLimits(t *testing.T) {
	var w window
	start := time.Unix(0, 0)
	for i := range perBotHour {
		now := start.Add(time.Duration(i/perBotMinute) * time.Minute)
		if w.admit(int64(i), now) != serve {
			t.Fatal("early global limit", i)
		}
		if i == perBotMinute-1 && w.admit(999, now) != drop {
			t.Fatal("minute cap")
		}
	}
	for i := range 1000 {
		if w.admit(int64(i), start.Add(10*time.Minute)) != drop {
			t.Fatal("hour cap")
		}
	}
	if len(w) != perBotHour || w.admit(1, start.Add(time.Hour)) != serve {
		t.Fatal("history is unbounded or never expires")
	}
}

func TestPollPrivateOnly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	sent := make(chan string, 2)
	done := make(chan struct{})
	mock(t, func(r *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/getUpdates":
			if bytes.Contains(raw, []byte(`"offset":0`)) {
				return response("application/json", `{"ok":true,"result":[
				{"update_id":100,"message":{"chat":{"id":1,"type":"group"},"text":"hello"}},
				{"update_id":101,"message":{"chat":{"id":2,"type":"private"},"text":"/start"}}
				]}`), nil
			}
			if !bytes.Contains(raw, []byte(`"offset":102`)) {
				t.Error("wrong offset")
			}
			<-ctx.Done()
			return nil, ctx.Err()
		case "/sendMessage":
			sent <- string(raw)
			return response("application/json", `{"ok":true,"result":{}}`), nil
		default:
			return nil, fmt.Errorf("unexpected request")
		}
	})
	go func() {
		(bot{"https://api.example/"}).poll(ctx)
		close(done)
	}()
	select {
	case message := <-sent:
		if !strings.Contains(message, `"chat_id":2`) || !strings.Contains(message, welcome) {
			t.Errorf("unexpected message %s", message)
		}
	case <-ctx.Done():
		t.Error("no private reply")
	}
	cancel()
	<-done
}
