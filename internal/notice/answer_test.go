package notice

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestACardTakesAnAnswerOnlyWhereOneCanComeBack(t *testing.T) {
	e := Event{ID: 7, Producer: "beacon", Kind: "request.answered", Key: "k", Title: "Which day?", Answers: true, Actions: []Action{{Title: "Close", Path: "/close"}}}
	text := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	for name, c := range map[string]struct {
		card  any
		box   bool
		close bool
	}{
		"the bot's":           {BotCard(e, "", time.UTC), true, true},
		"after an answer":     {AnsweredCard(e, "Sent to Beacon.", time.UTC), true, true},
		"after a press":       {BotCard(e, "Ada closed it.", time.UTC), false, false},
		"a Workflows webhook": {teamsMessage(e, time.UTC), false, false},
	} {
		got := text(c.card)
		if strings.Contains(got, `"Input.Text"`) != c.box || strings.Contains(got, `"verb":"reply"`) != c.box {
			t.Errorf("%s: a box to answer in should be %v: %s", name, c.box, got)
		}
		if strings.Contains(got, `"verb":"act"`) != c.close {
			t.Errorf("%s: the other button should be %v", name, c.close)
		}
	}
	e.Answers = false
	if got := text(BotCard(e, "", time.UTC)); strings.Contains(got, "Input.Text") {
		t.Error("an event nobody takes answers to has a box")
	}
}

func TestAReplyTokenHasALength(t *testing.T) {
	for token, ok := range map[string]bool{"": false, "x": true, strings.Repeat("x", MaxReplyToken): true, strings.Repeat("x", MaxReplyToken+1): false} {
		e := Event{Producer: "beacon", Kind: "a.b", Key: "k", Title: "t", Reply: &Reply{Token: token}}
		if err := e.Validate(); (err == nil) != ok {
			t.Errorf("%d characters: %v", len(token), err)
		}
	}
}

func TestAnAnswerIsTriedForThreeDays(t *testing.T) {
	came := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	now, tries := came, 0
	for again := true; again; {
		tries++
		now, again = AnswerWait(tries, came, now)
	}
	if got := now.Sub(came); got < 72*time.Hour || got > 74*time.Hour || tries < 60 {
		t.Errorf("%d tries over %s", tries, got)
	}
}
