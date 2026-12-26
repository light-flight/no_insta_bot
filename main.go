package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

const welcome = "Пришли ссылку на публичный Instagram Reel. Я верну видео, которое можно переслать друзьям."

func main() {
	token := os.Getenv("TELEGRAM_BOT_TOKEN")
	if file := os.Getenv("TELEGRAM_BOT_TOKEN_FILE"); file != "" {
		data, err := os.ReadFile(file)
		if err != nil {
			log.Fatal("Cannot read token file")
		}
		token = strings.TrimSpace(string(data))
	}
	if token == "" || strings.ContainsAny(token, "/ ?#\r\n") {
		log.Fatal("Set TELEGRAM_BOT_TOKEN or TELEGRAM_BOT_TOKEN_FILE")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	b := bot{api: "https://api.telegram.org/bot" + token + "/"}
	if _, err := b.call(ctx, "getMe", map[string]any{}); err != nil {
		log.Fatal(err)
	}
	log.Print("Telegram connected, starting long polling")
	b.poll(ctx)
}

func (b bot) poll(ctx context.Context) {
	var offset int64
	var limits window
	slots := make(chan struct{}, parallel)
	for ctx.Err() == nil {
		reply, err := b.call(ctx, "getUpdates", map[string]any{
			"offset": offset, "timeout": 30, "limit": 30, "allowed_updates": []string{"message"},
		})
		var updates []update
		if err != nil || json.Unmarshal(reply.Result, &updates) != nil {
			if ctx.Err() != nil {
				return
			}
			log.Print("Polling failed, retrying")
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Duration(max(3, reply.Parameters.Retry)) * time.Second):
			}
			continue
		}
		for _, u := range updates {
			offset = u.ID + 1
			m := u.Message
			if m.Chat.Type != "private" || m.Chat.ID <= 0 {
				continue
			}
			text := strings.TrimSpace(m.Text)
			if text == "" {
				text = strings.TrimSpace(m.Caption)
			}
			if text == "" {
				continue
			}
			action := limits.admit(m.Chat.ID, time.Now())
			if action == drop {
				continue
			}
			select {
			case <-ctx.Done():
				return
			case slots <- struct{}{}:
			}
			go func() {
				defer func() { <-slots }()
				b.handle(ctx, m.Chat.ID, text, action)
			}()
		}
	}
}

func (b bot) handle(ctx context.Context, chat int64, text string, action decision) {
	message := welcome
	switch {
	case action == warnHour:
		message = "Лимит — 30 запросов в час. Попробуй позже."
	case action == warnMinute:
		message = "Лимит — 5 запросов в минуту. Подожди немного."
	case instagramLink.MatchString(text):
		start := time.Now()
		err := b.forward(ctx, chat, text)
		if err == nil {
			log.Printf("Video sent in %d ms", time.Since(start).Milliseconds())
			return
		}
		log.Printf("Video failed: %v", err)
		switch {
		case errors.Is(err, tooLarge):
			message = "Видео больше 50 МБ. Я не могу отправить такой файл."
		case errors.Is(err, unavailable):
			message = "Не удалось получить видео. Проверь, что ролик доступен без входа в Instagram, или попробуй позже."
		default:
			message = "Не удалось отправить видео. Попробуй ещё раз позже."
		}
	}
	if ctx.Err() != nil {
		return
	}
	if _, err := b.call(ctx, "sendMessage", map[string]any{"chat_id": chat, "text": message}); err != nil {
		log.Print(err)
	}
}

func (b bot) forward(ctx context.Context, chat int64, text string) error {
	stopStatus := b.startUploadStatus(ctx, chat)
	defer stopStatus()

	lookup, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	code, err := shortcode(lookup, text)
	if err != nil {
		return err
	}
	clip, err := lookupReel(lookup, code)
	if err != nil {
		return err
	}
	transfer, done := context.WithTimeout(ctx, 60*time.Second)
	defer done()
	video, err := openVideo(transfer, clip.URL)
	if err != nil {
		return err
	}
	defer video.Body.Close()
	return b.sendVideo(transfer, chat, clip, video)
}
