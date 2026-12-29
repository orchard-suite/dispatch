package notice

import (
	"fmt"
	"strings"
	"time"
)

// Brief is what an event says, laid out in parts a producer fills and
// dispatch draws: one content for every medium, each in its own look. A
// producer never says how a part looks. What a brief leaves out is drawn
// from the event itself: the headline from its title, and the blocks from
// its text and facts.
type Brief struct {
	// Over is the line above the headline: what is done, and to what.
	Over []Span `json:"over,omitempty"`
	// Headline is the event in one sentence.
	Headline string `json:"headline,omitempty"`
	// Place is where it happens.
	Place *Place `json:"place,omitempty"`
	// By is who asked, and Due is when it must be decided.
	By  string     `json:"by,omitempty"`
	Due *time.Time `json:"due,omitempty"`
	// Blocks are read in order.
	Blocks []Block `json:"blocks,omitempty"`
	// Pictures are what its things wear, by id. Mail shows them; no other
	// medium is given them.
	Pictures []Picture `json:"pictures,omitempty"`
}

// Place is where an event happens; a live one is a place people use.
type Place struct {
	Name string `json:"name"`
	Live bool   `json:"live,omitempty"`
}

// Tone says how a run of words is meant, never its color.
type Tone string

const (
	Plain  Tone = ""
	Strong Tone = "strong"
	Hushed Tone = "quiet"
	Thing  Tone = "thing"
	Bad    Tone = "bad"
	Warn   Tone = "warn"
	Good   Tone = "good"
)

// Tones are every tone a span may have.
var Tones = []string{string(Plain), string(Strong), string(Hushed), string(Thing), string(Bad), string(Warn), string(Good)}

// Span is a run of words in one tone. A thing may wear a picture of the
// brief, and another where the reader's mail is dark.
type Span struct {
	Text    string `json:"text"`
	Tone    Tone   `json:"tone,omitempty"`
	Picture string `json:"picture,omitempty"`
	Dark    string `json:"dark,omitempty"`
}

// BlockKind is what a block is.
type BlockKind string

const (
	// Callout is what a reader must know before the rest.
	Callout BlockKind = "callout"
	// Changes is a titled list of things and what happens to each.
	Changes BlockKind = "changes"
	// Prose is written lines, with a title or without.
	Prose BlockKind = "prose"
)

// BlockKinds are every kind of block.
var BlockKinds = []string{string(Callout), string(Changes), string(Prose)}

// Block is one part of a brief: a callout or prose has lines, and changes
// have rows. Count is how many things its title counts, and More how many
// of them its rows leave out.
type Block struct {
	Kind  BlockKind `json:"kind"`
	Title string    `json:"title,omitempty"`
	Count int       `json:"count,omitempty"`
	Lines []string  `json:"lines,omitempty"`
	Rows  []Row     `json:"rows,omitempty"`
	More  int       `json:"more,omitempty"`
}

// Act is what happens to a row's thing.
type Act string

// Row is one change: what happens, the sentence that says it, and a quiet
// line under it. Count is how many things it stands for, when they changed
// alike and it says them as one.
type Row struct {
	Act   Act    `json:"act"`
	Line  []Span `json:"line"`
	Under string `json:"under,omitempty"`
	Count int    `json:"count,omitempty"`
}

// acts are each act's sign and the tone it is drawn in.
var acts = map[Act]struct {
	Sign string
	Tone string
}{
	"remove":  {"−", "bad"},
	"replace": {"±", "warn"},
	"change":  {"~", "blue"},
	"add":     {"+", "good"},
	"import":  {"⇣", "quiet"},
}

// What one brief may hold.
const (
	MaxBlocks = 20
	MaxRows   = 60
	maxLines  = 20
	maxSpans  = 12
	maxWords  = 500
)

// validate checks a brief the way the API takes it.
func (b Brief) validate() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: brief: %s", ErrInvalid, fmt.Sprintf(format, args...))
	}
	if _, err := checkPictures(b.Pictures); err != nil {
		return err
	}
	switch {
	case len(b.Headline) > maxWords || len(b.By) > maxWords:
		return bad("headline and by must each be at most %d characters", maxWords)
	case b.Place != nil && (b.Place.Name == "" || len(b.Place.Name) > 100):
		return bad("place needs a name of at most 100 characters")
	case len(b.Blocks) > MaxBlocks:
		return bad("at most %d blocks", MaxBlocks)
	}
	known := map[string]bool{"": true}
	for _, p := range b.Pictures {
		known[p.ID] = true
	}
	spans := func(at string, line []Span) error {
		if len(line) > maxSpans {
			return bad("%s: at most %d spans", at, maxSpans)
		}
		for _, s := range line {
			switch {
			case s.Text == "" || len(s.Text) > maxWords:
				return bad("%s: a span needs a text of at most %d characters", at, maxWords)
			case !oneOf(string(s.Tone), Tones):
				return bad("%s: a span's tone is strong, quiet, thing, bad, warn, or good", at)
			case !known[s.Picture] || !known[s.Dark]:
				return bad("%s: a span's picture must be one of the brief's", at)
			case s.Picture != "" && s.Tone != Thing:
				return bad("%s: only a thing wears a picture", at)
			}
		}
		return nil
	}
	if err := spans("over", b.Over); err != nil {
		return err
	}
	rows := 0
	for i, bl := range b.Blocks {
		at := fmt.Sprintf("block %d", i+1)
		switch {
		case !oneOf(string(bl.Kind), BlockKinds):
			return bad("%s: kind is callout, changes, or prose", at)
		case len(bl.Title) > 100:
			return bad("%s: title must be at most 100 characters", at)
		case bl.Kind == Changes && (len(bl.Rows) == 0 || len(bl.Lines) > 0 || bl.Title == ""):
			return bad("%s: changes need a title and rows, and have no lines", at)
		case bl.Kind != Changes && (len(bl.Lines) == 0 || len(bl.Rows) > 0):
			return bad("%s: a %s needs lines, and has no rows", at, bl.Kind)
		case len(bl.Lines) > maxLines:
			return bad("%s: at most %d lines", at, maxLines)
		case bl.Count < 0 || bl.More < 0:
			return bad("%s: count and more are never negative", at)
		}
		for _, l := range bl.Lines {
			if l == "" || len(l) > 2*maxWords {
				return bad("%s: a line is 1 to %d characters", at, 2*maxWords)
			}
		}
		for j, r := range bl.Rows {
			where := fmt.Sprintf("%s row %d", at, j+1)
			if _, ok := acts[r.Act]; !ok {
				return bad("%s: act is remove, replace, change, add, or import", where)
			}
			if r.Count < 0 {
				return bad("%s: count is never negative", where)
			}
			if len(r.Line) == 0 || len(r.Under) > maxWords {
				return bad("%s: a row needs a line, and an under of at most %d characters", where, maxWords)
			}
			if err := spans(where, r.Line); err != nil {
				return err
			}
		}
		rows += len(bl.Rows)
	}
	if rows > MaxRows {
		return bad("at most %d rows in all", MaxRows)
	}
	return nil
}

// headline is the event in one sentence: its brief's, or its title.
func (e Event) headline() string {
	if e.Brief != nil && e.Brief.Headline != "" {
		return e.Brief.Headline
	}
	return e.Title
}

// laid says whether the event's brief lays out its blocks, so its text and
// facts are not drawn beside them.
func (e Event) laid() bool { return e.Brief != nil && len(e.Brief.Blocks) > 0 }

// asked is who asked and by when it must be decided, in a sentence each.
func (b *Brief) asked(loc *time.Location) (by, due string) {
	if b == nil {
		return "", ""
	}
	if b.Due != nil {
		due = Moment(*b.Due, loc)
	}
	return b.By, due
}

// Moment is a time as people read it, in their zone.
func Moment(t time.Time, loc *time.Location) string {
	return t.In(zoneOr(loc)).Format("Jan 2, 3:04 PM MST")
}

func zoneOr(loc *time.Location) *time.Location {
	if loc == nil {
		return time.UTC
	}
	return loc
}

// words joins spans as plain text.
func words(line []Span) string {
	out := make([]string, len(line))
	for i, s := range line {
		out[i] = s.Text
	}
	return strings.Join(out, " ")
}

// Words is the brief's blocks as plain lines, for a medium with no layout
// of its own.
func (b Brief) Words() string {
	var t strings.Builder
	for _, bl := range b.Blocks {
		if bl.Title != "" {
			t.WriteString(bl.heading() + "\n")
		}
		for _, l := range bl.Lines {
			t.WriteString(l + "\n")
		}
		for _, r := range bl.Rows {
			t.WriteString(acts[r.Act].Sign + " " + words(r.Line) + "\n")
			if r.Under != "" {
				t.WriteString("  " + r.Under + "\n")
			}
		}
		if bl.More > 0 {
			t.WriteString(bl.more() + "\n")
		}
		t.WriteString("\n")
	}
	return strings.TrimRight(t.String(), "\n")
}

func (bl Block) heading() string {
	if bl.Count > 0 {
		return fmt.Sprintf("%s %d", bl.Title, bl.Count)
	}
	return bl.Title
}

func (bl Block) more() string { return fmt.Sprintf("And %d more.", bl.More) }
