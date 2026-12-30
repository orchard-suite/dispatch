package notice

import (
	"encoding/json"
	"fmt"
	"time"
)

// Body is what a channel of the kind is sent for the event. A bot channel
// is sent its card by the bot (BotCard), not a body.
// Times are said in loc, the desk's zone.
func Body(kind Kind, e Event, loc *time.Location) ([]byte, error) {
	switch kind {
	case Teams:
		return json.Marshal(teamsMessage(e, loc))
	case Webhook:
		return json.Marshal(map[string]any{"event": e.Bare()})
	}
	return nil, fmt.Errorf("%w: no channel kind %q", ErrInvalid, kind)
}

// teamsMessage is the envelope a Teams Workflows webhook takes: a message
// with one Adaptive Card. A webhook card cannot act, so it shows the links
// and leaves the actions out.
func teamsMessage(e Event, loc *time.Location) map[string]any {
	return map[string]any{
		"type": "message",
		"attachments": []map[string]any{{
			"contentType": "application/vnd.microsoft.card.adaptive",
			"contentUrl":  nil,
			"content":     card(unanswerable(e), nil, "", loc),
		}},
	}
}

// unanswerable is the event for a card that cannot send an answer back.
func unanswerable(e Event) Event {
	e.Answers = false
	return e
}

// ActVerb is the Action.Execute verb a bot card's buttons send; their data
// names the event and the action's place in it.
const ActVerb = "act"

// ReplyVerb is the Action.Execute verb of a bot card's Reply button; its
// data names the event, and Teams adds what was typed under ReplyInput.
const (
	ReplyVerb  = "reply"
	ReplyInput = "reply"
)

// MaxChatAnswer is the most characters an answer typed in a chat holds,
// which is what Discord's box takes.
const MaxChatAnswer = 4000

// ActData is the data a bot card's button sends back.
type ActData struct {
	Event  int64  `json:"event"`
	Action int    `json:"action"`
	Reply  string `json:"reply,omitempty"`
}

// BotCard is the card the bot posts: the event, its actions as buttons that
// call back to the bot, and its links. After someone acted, note says what
// they did and the buttons are gone. An event that can be answered has a box
// to type in, until someone acted.
func BotCard(e Event, note string, loc *time.Location) map[string]any {
	if note != "" {
		e.Answers = false
		return card(e, nil, note, loc)
	}
	return card(e, cardButtons(e), "", loc)
}

// AnsweredCard is the bot's card after someone typed an answer: note says
// what came of it, the box is empty, and every button is still there.
func AnsweredCard(e Event, note string, loc *time.Location) map[string]any {
	return card(e, cardButtons(e), note, loc)
}

func cardButtons(e Event) []map[string]any {
	buttons := make([]map[string]any, 0, len(e.Actions))
	for i, a := range e.Actions {
		b := map[string]any{"type": "Action.Execute", "title": a.Title, "verb": ActVerb, "data": ActData{Event: e.ID, Action: i}}
		if a.Style != "" {
			b["style"] = a.Style
		}
		buttons = append(buttons, b)
	}
	if e.Answers {
		buttons = append(buttons, map[string]any{"type": "Action.Execute", "title": "Reply", "verb": ReplyVerb, "data": map[string]any{"event": e.ID}})
	}
	return buttons
}

// cardBytes is the most a card's JSON holds: Teams refuses a message past
// 28 KB, and the envelope takes some of it.
const cardBytes = 24 << 10

// card is the event as an Adaptive Card. Teams renders version 1.5; 1.4 is
// used so older clients render it too, and it is the first with
// Action.Execute. A brief too large for Teams shows fewer rows and says how
// many it left out.
func card(e Event, buttons []map[string]any, note string, loc *time.Location) map[string]any {
	c := cardOf(e, buttons, note, loc, MaxRows)
	for rows := 24; rows > 0; rows /= 2 {
		if raw, err := json.Marshal(c); err != nil || len(raw) <= cardBytes {
			break
		}
		c = cardOf(e, buttons, note, loc, rows)
	}
	return c
}

func cardOf(e Event, buttons []map[string]any, note string, loc *time.Location, rows int) map[string]any {
	var body []map[string]any
	if b := e.Brief; b != nil {
		over := append([]Span(nil), b.Over...)
		if b.Place != nil {
			over = append(over, Span{Text: "· " + b.Place.Name})
		}
		if len(over) > 0 {
			body = append(body, rich(over, true))
		}
	}
	size := "Medium"
	if e.Brief != nil {
		size = "Large"
	}
	body = append(body, map[string]any{"type": "TextBlock", "text": e.headline(), "weight": "Bolder", "size": size, "wrap": true, "spacing": "Small", "color": teamsColor(e.Severity)})
	if by, due := e.Brief.asked(loc); by != "" || due != "" {
		said := ""
		if by != "" {
			said = "Asked by " + by + ". "
		}
		if due != "" {
			said += "Decide by " + due + "."
		}
		body = append(body, map[string]any{"type": "TextBlock", "text": said, "isSubtle": true, "wrap": true, "spacing": "Small"})
	}
	if e.laid() {
		body = append(body, cardBlocks(e.Brief.Blocks, rows)...)
	} else {
		body = append(body, cardWords(e)...)
	}
	if note != "" {
		body = append(body, map[string]any{"type": "TextBlock", "text": note, "weight": "Bolder", "wrap": true})
	}
	if !e.laid() {
		body = append(body, map[string]any{"type": "TextBlock", "text": "From " + e.Producer + " · " + Moment(e.At, loc), "isSubtle": true, "size": "Small", "wrap": true})
	}
	if e.Answers {
		body = append(body, map[string]any{"type": "Input.Text", "id": ReplyInput, "isMultiline": true, "maxLength": MaxChatAnswer, "placeholder": "Write an answer to " + Called(e.Producer), "spacing": "Medium"})
	}
	c := map[string]any{
		"$schema": "http://adaptivecards.io/schemas/adaptive-card.json",
		"type":    "AdaptiveCard",
		"version": "1.4",
		"msteams": map[string]any{"width": "Full"},
		"body":    body,
	}
	actions := buttons
	for _, l := range e.Links {
		actions = append(actions, map[string]any{"type": "Action.OpenUrl", "title": l.Title, "url": l.URL})
	}
	if len(actions) > 0 {
		c["actions"] = actions
	}
	return c
}

// cardWords is an event's own text and facts, for one with no blocks.
func cardWords(e Event) []map[string]any {
	var body []map[string]any
	if e.Text != "" {
		body = append(body, map[string]any{"type": "TextBlock", "text": e.Text, "wrap": true})
	}
	var facts []map[string]string
	for _, f := range letterFacts(e) {
		facts = append(facts, map[string]string{"title": f.Name, "value": f.Value})
	}
	if e.Severity != "" {
		facts = append(facts, map[string]string{"title": "Severity", "value": e.Severity})
	}
	if len(facts) > 0 {
		body = append(body, map[string]any{"type": "FactSet", "facts": facts})
	}
	return body
}

// cardBlocks is a brief's blocks as card elements, at most the given rows in
// all. A row is its sign beside its sentence, in runs of text, which Teams
// never reads as Markdown.
func cardBlocks(blocks []Block, rows int) []map[string]any {
	var body []map[string]any
	for _, b := range blocks {
		lines := make([]map[string]any, 0, len(b.Lines))
		for _, l := range b.Lines {
			lines = append(lines, rich([]Span{{Text: l}}, false))
		}
		if b.Kind == Callout {
			body = append(body, map[string]any{"type": "Container", "style": "warning", "bleed": true, "spacing": "Medium", "items": lines})
			continue
		}
		if b.Title != "" {
			title := rich([]Span{{Text: b.heading()}}, true)
			title["spacing"] = "Medium"
			body = append(body, title)
		}
		body = append(body, lines...)
		more := b.More
		for _, r := range b.Rows {
			if rows == 0 {
				more += max(r.Count, 1)
				continue
			}
			rows--
			body = append(body, map[string]any{"type": "ColumnSet", "spacing": "Small", "columns": []map[string]any{
				{"type": "Column", "width": "16px", "items": []map[string]any{{"type": "TextBlock", "text": acts[r.Act].Sign, "weight": "Bolder", "color": toneColor[acts[r.Act].Tone]}}},
				{"type": "Column", "width": "stretch", "items": []map[string]any{rich(chatRow(r.Line), false)}},
			}})
		}
		if more > 0 {
			b.More = more
			body = append(body, map[string]any{"type": "TextBlock", "text": b.more(), "isSubtle": true, "spacing": "Small"})
		}
	}
	return body
}

// chatRow is a row's sentence for a chat, which is narrow and has its page a
// click away: the quiet words after a named thing are left to the page, and
// after a count they are set off by a colon. Its sign alone is colored.
func chatRow(line []Span) []Span {
	out := make([]Span, 0, len(line))
	for _, s := range line {
		switch {
		case s.Tone == Hushed && line[0].Tone == Thing:
			continue
		case s.Tone == Hushed && len(out) > 0:
			out[len(out)-1].Text += ":"
		}
		if s.Tone != Strong && s.Tone != Thing {
			s.Tone = Plain
		}
		out = append(out, s)
	}
	return out
}

// toneColor is each tone as Teams names a color.
var toneColor = map[string]string{"bad": "Attention", "warn": "Warning", "good": "Good", "blue": "Accent", "quiet": "Default"}

// rich is spans as one block of text runs; small is a quiet line over or
// between other things.
func rich(line []Span, small bool) map[string]any {
	runs := make([]map[string]any, 0, len(line))
	for i, s := range line {
		text := s.Text
		if i < len(line)-1 {
			text += " "
		}
		run := map[string]any{"type": "TextRun", "text": text}
		if s.Tone == Strong || s.Tone == Thing {
			run["weight"] = "Bolder"
		}
		if c := toneColor[string(s.Tone)]; c != "" && s.Tone != Hushed {
			run["color"] = c
		}
		if small {
			run["size"], run["isSubtle"] = "Small", true
			delete(run, "weight")
		} else if s.Tone == Hushed {
			run["isSubtle"] = true
		}
		runs = append(runs, run)
	}
	return map[string]any{"type": "RichTextBlock", "inlines": runs, "spacing": "Small"}
}

func teamsColor(severity string) string {
	switch severity {
	case "critical":
		return "Attention"
	case "warning":
		return "Warning"
	}
	return "Default"
}
