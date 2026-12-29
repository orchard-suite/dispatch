package notice

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func central(t *testing.T) *time.Location {
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// briefed is an approval with its plan laid out.
func briefed() Event {
	e := event()
	due := time.Date(2026, 11, 7, 18, 19, 0, 0, time.UTC)
	e.Text, e.Facts = "RAW TEXT", []Fact{{"Raw", "RAW FACT"}}
	e.Actions = []Action{{Title: "Approve", Path: "/v1/runs/1/approve", Done: "approved"}}
	e.Brief = &Brief{
		Over: []Span{{Text: "Put a change live on"}, {Text: "beacon", Tone: Strong}}, Headline: "Removes 1 and changes 25.",
		Place: &Place{Name: "acme-prod", Live: true}, By: "avery", Due: &due,
		Blocks: []Block{
			{Kind: Callout, Title: "Why you are asked", Lines: []string{"Nobody could name what 1 part does."}},
			{Kind: Changes, Title: "Access taken away", Count: 1, Rows: []Row{{Act: "remove", Line: []Span{{Text: "beacon_worker", Tone: Thing, Picture: "k8s", Dark: "k8s-dark"}, {Text: "can no longer sign in as", Tone: Bad}, {Text: "<beacon>", Tone: Thing}}}}},
			{Kind: Changes, Title: "Changed in place", Count: 25, Rows: []Row{{Act: "change", Line: []Span{{Text: "3 app registrations", Tone: Strong}}, Under: "Comet, and 2 more like it"}}, More: 22},
		},
		Pictures: []Picture{{ID: "k8s", Type: "image/png", Data: []byte("a")}, {ID: "k8s-dark", Type: "image/png", Data: []byte("b")}},
	}
	return e
}

func TestABriefIsTheLetter(t *testing.T) {
	e := briefed()
	if err := e.Validate(); err != nil {
		t.Fatal(err)
	}
	l := Mail(e, "", central(t))
	for _, want := range []string{"Removes 1 and changes 25.", "acme-prod", "Decide by", "Nov 7, 12:19 PM CST", "Review and decide", "https://orrery.example.org/runs/1",
		`src="cid:k8s"`, `src="cid:k8s-dark"`, "can no longer sign in as", "&lt;beacon&gt;", "Comet, and 2 more like it", "And 22 more.", "From Orrery through Dispatch, Nov 6 at 6:00 AM CST", "</html>"} {
		if !strings.Contains(l.HTML, want) {
			t.Errorf("the letter lacks %q", want)
		}
	}
	for _, not := range []string{"RAW", "ZgotmplZ", "UTC"} {
		if strings.Contains(l.HTML, not) || strings.Contains(l.Text, not) {
			t.Errorf("the letter holds %q", not)
		}
	}
	if !strings.Contains(l.Text, "− beacon_worker can no longer sign in as <beacon>") || !strings.Contains(l.Text, "Decide by Nov 7, 12:19 PM CST") {
		t.Errorf("plain text: %s", l.Text)
	}
	if len(l.Pictures) != 2 {
		t.Errorf("pictures: %d", len(l.Pictures))
	}
}

func TestAnEventWithNoBriefIsDrawnFromItsWords(t *testing.T) {
	e := event()
	e.Text, e.Severity = "First line\nSecond line", "critical"
	l := Mail(e, "https://dispatch.example.org/pages/1", nil)
	for _, want := range []string{e.Title, "First line<br>Second line", "Critical", "Environment", "Acknowledge", "Approve in Orrery", "</html>"} {
		if !strings.Contains(l.HTML, want) {
			t.Errorf("the letter lacks %q", want)
		}
	}
	// A brief that only says what stands over the headline keeps the rest.
	e.Brief = &Brief{Over: []Span{{Text: "Failed", Tone: Bad}}}
	l = Mail(e, "", nil)
	for _, want := range []string{"Failed", e.Title, "Second line", "Environment"} {
		if !strings.Contains(l.HTML, want) {
			t.Errorf("a brief with no blocks lost %q", want)
		}
	}
	if strings.Contains(l.HTML, ">Critical<") {
		t.Error("the severity stands over a brief that says its own")
	}
}

func TestABriefIsATeamsCard(t *testing.T) {
	e := briefed()
	raw, _ := json.Marshal(BotCard(e, "", central(t)))
	for _, want := range []string{"Removes 1 and changes 25.", "· acme-prod", "Asked by avery. Decide by Nov 7, 12:19 PM CST.", `"style":"warning"`, "beacon_worker", "Action.Execute", "And 22 more."} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("the card lacks %q: %s", want, raw)
		}
	}
	if strings.Contains(string(raw), "RAW") {
		t.Errorf("the card holds the raw words: %s", raw)
	}
	body, err := Body(Webhook, e, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "pictures") || !strings.Contains(string(body), `"headline"`) {
		t.Errorf("webhook: %s", body)
	}
	if len(e.Brief.Pictures) != 2 {
		t.Error("a webhook took the event's own pictures")
	}
}

func TestALargeBriefStillFitsTeams(t *testing.T) {
	e := briefed()
	rows := make([]Row, MaxRows)
	for i := range rows {
		rows[i] = Row{Act: "add", Line: []Span{{Text: fmt.Sprintf("thing %d %s", i, strings.Repeat("x", 450)), Tone: Thing}}}
	}
	e.Brief.Blocks = []Block{{Kind: Changes, Title: "New things", Count: 70, Rows: rows, More: 10}}
	if err := e.Validate(); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(BotCard(e, "", nil))
	if len(raw) > cardBytes {
		t.Fatalf("the card holds %d bytes", len(raw))
	}
	// A row that stands for many things counts them all when it is left out.
	e.Brief.Blocks[0].Rows[59].Count = 25
	many, _ := json.Marshal(BotCard(e, "", nil))
	if !strings.Contains(string(many), "And 70 more.") {
		t.Error("a row of 25 left out is not counted as 25")
	}
	if !strings.Contains(string(raw), "thing 0 ") || !strings.Contains(string(raw), "And 46 more.") {
		t.Errorf("the card does not say what it left out: %s", raw[len(raw)-600:])
	}
}

func TestABriefIsChecked(t *testing.T) {
	for name, bad := range map[string]func(*Brief){
		"a tone":            func(b *Brief) { b.Over[0].Tone = "purple" },
		"an act":            func(b *Brief) { b.Blocks[1].Rows[0].Act = "explode" },
		"a block":           func(b *Brief) { b.Blocks[0].Kind = "html" },
		"an unknown image":  func(b *Brief) { b.Blocks[1].Rows[0].Line[0].Picture = "gone" },
		"a picture on text": func(b *Brief) { b.Over[0].Picture = "k8s" },
		"no lines":          func(b *Brief) { b.Blocks[0].Lines = nil },
		"no rows":           func(b *Brief) { b.Blocks[1].Rows = nil },
		"too many rows":     func(b *Brief) { b.Blocks[1].Rows = make([]Row, MaxRows+1) },
		"a nameless place":  func(b *Brief) { b.Place.Name = "" },
	} {
		e := briefed()
		bad(e.Brief)
		if err := e.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s was taken: %v", name, err)
		}
	}
}

func TestAChatRowIsShort(t *testing.T) {
	named := chatRow([]Span{{Text: "beacon", Tone: Thing}, {Text: "is changed"}, {Text: "owners", Tone: Hushed}})
	if got := words(named); got != "beacon is changed" {
		t.Errorf("a named thing: %q", got)
	}
	counted := chatRow([]Span{{Text: "3 apps", Tone: Strong}, {Text: "are changed"}, {Text: "owners", Tone: Hushed}})
	if got := words(counted); got != "3 apps are changed: owners" {
		t.Errorf("a count: %q", got)
	}
}
