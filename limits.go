package main

import "time"

const (
	perUserMinute = 5
	perUserHour   = 30
	perBotMinute  = 30
	perBotHour    = 120
	parallel      = 3
)

type decision int

const (
	drop decision = iota
	serve
	warnMinute
	warnHour
)

type hit struct {
	at     time.Time
	chat   int64
	action decision
}

// Only the polling loop updates the window. Even with many different senders
// the history contains at most perBotHour entries, including warnings.
type window []hit

func (w *window) admit(chat int64, now time.Time) decision {
	for len(*w) > 0 && now.Sub((*w)[0].at) >= time.Hour {
		*w = (*w)[1:]
	}
	var totalMinute, userMinute, userHour int
	var warned bool
	for _, h := range *w {
		recent := now.Sub(h.at) < time.Minute
		if recent {
			totalMinute++
		}
		if h.chat != chat {
			continue
		}
		if h.action == serve {
			userHour++
			if recent {
				userMinute++
			}
		} else if recent {
			warned = true
		}
	}
	if len(*w) >= perBotHour || totalMinute >= perBotMinute {
		return drop
	}
	action := serve
	if userHour >= perUserHour {
		action = warnHour
	} else if userMinute >= perUserMinute {
		action = warnMinute
	}
	if action != serve && warned {
		return drop
	}
	*w = append(*w, hit{now, chat, action})
	return action
}
