package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

const maxVideo = 50 << 20

var (
	instagramLink = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_./-])(?:https?://)?(?:(?:www|m)\.)?instagram\.com/((?:share/(?:reel/)?|(?:[a-z0-9_.]+/)?(?:reels?|p)/)([a-z0-9_-]{5,32}))(?:$|[/?#\s),.!;:])`)
	mediaKey      = regexp.MustCompile(`"xig_polaris_media"\s*:\s*\{`)
	unavailable   = errors.New("no public video")
	tooLarge      = errors.New("video too large")
)

// A share link carries an opaque ID, not the shortcode used by /p/.
func shortcode(ctx context.Context, text string) (string, error) {
	m := instagramLink.FindStringSubmatch(text)
	if m == nil {
		return "", unavailable
	}
	if !strings.HasPrefix(strings.ToLower(m[1]), "share/") {
		return m[2], nil
	}
	resp, err := get(ctx, "https://www.instagram.com/"+m[1]+"/")
	if err != nil {
		return "", unavailable
	}
	defer resp.Body.Close()
	loc, err := resp.Location()
	if err != nil || resp.StatusCode/100 != 3 || loc.Host != "www.instagram.com" && loc.Host != "instagram.com" {
		return "", unavailable
	}
	next := instagramLink.FindStringSubmatch("https://www.instagram.com" + loc.Path)
	if next == nil || strings.HasPrefix(strings.ToLower(next[1]), "share/") {
		return "", unavailable
	}
	return next[2], nil
}

func get(ctx context.Context, target string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "no-insta-bot/1.0 (+https://github.com/light-flight/no_insta_bot)")
	if req.URL.Hostname() == "www.instagram.com" {
		req.Header.Set("Accept", "text/html")
	} else {
		req.Header.Set("Accept", "video/mp4")
	}
	return client.Do(req)
}

func cdnURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || !strings.HasSuffix(u.Path, ".mp4") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return strings.HasSuffix(host, ".cdninstagram.com") || strings.HasSuffix(host, ".fbcdn.net") || strings.HasSuffix(host, ".instagram.com")
}

type reel struct {
	URL    string
	Width  int
	Height int
}

// Decode only the requested post. Related posts can appear in the same page.
func extract(r io.Reader, code string) (reel, error) {
	page := bufio.NewScanner(io.LimitReader(r, 4<<20))
	page.Buffer(make([]byte, 32<<10), 4<<20)
	page.Split(func(data []byte, eof bool) (int, []byte, error) {
		if i := bytes.Index(data, []byte("</script>")); i >= 0 {
			return i + len("</script>"), data[:i], nil
		}
		if eof && len(data) > 0 {
			return len(data), data, nil
		}
		return 0, nil, nil
	})
	for page.Scan() {
		block := page.Bytes()
		for _, match := range mediaKey.FindAllIndex(block, -1) {
			var post struct {
				Code string `json:"code"`
				Clip struct {
					Code   string `json:"code"`
					Type   int    `json:"media_type"`
					Width  int    `json:"original_width"`
					Height int    `json:"original_height"`
					Videos []reel `json:"video_versions"`
				} `json:"if_not_gated_logged_out"`
			}
			dec := json.NewDecoder(bytes.NewReader(block[match[1]-1:]))
			if dec.Decode(&post) != nil || post.Code != code || post.Clip.Code != code || post.Clip.Type != 2 {
				continue
			}
			for _, video := range post.Clip.Videos {
				if cdnURL(video.URL) {
					if video.Width <= 0 || video.Height <= 0 {
						video.Width, video.Height = post.Clip.Width, post.Clip.Height
					}
					return video, nil
				}
			}
		}
	}
	return reel{}, unavailable
}

func lookupReel(ctx context.Context, code string) (reel, error) {
	resp, err := get(ctx, "https://www.instagram.com/p/"+code+"/")
	if err != nil {
		return reel{}, unavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return reel{}, unavailable
	}
	return extract(resp.Body, code)
}

func openVideo(ctx context.Context, raw string) (*http.Response, error) {
	if !cdnURL(raw) {
		return nil, unavailable
	}
	resp, err := get(ctx, raw)
	if err != nil {
		return nil, unavailable
	}
	if resp.ContentLength > maxVideo {
		resp.Body.Close()
		return nil, tooLarge
	}
	kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode != http.StatusOK || resp.ContentLength < 12 || kind != "video/mp4" {
		resp.Body.Close()
		return nil, unavailable
	}
	return resp, nil
}
