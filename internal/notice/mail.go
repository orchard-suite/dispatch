package notice

import (
	"bytes"
	"html/template"
	"image/color"
	"slices"
	"sort"
	"strings"
	"time"
)

// Letter is an event as an email: a subject, an HTML body, the same in
// plain text, and the pictures the HTML shows by content id.
type Letter struct {
	Subject  string
	HTML     string
	Text     string
	Pictures []Picture
	// ReplyTo is where a reply goes, and ID the letter's own Message-ID
	// without its brackets, which a reply names. Empty is the sender's own.
	ReplyTo string
	ID      string
}

// look is one part of a letter as it is styled: in every client inline, and
// where the reader's mail is dark, the colors that take its place.
type look struct{ light, dark string }

const (
	sans  = "font-family:-apple-system,'Segoe UI',Helvetica,Arial,sans-serif;"
	serif = "font-family:Georgia,'Times New Roman',serif;"
)

// thingGround is what a thing's name sits on in a light letter.
var thingGround = color.NRGBA{R: 0xe7, G: 0xeb, B: 0xf3, A: 255}

// looks are every part of a letter. A client that knows no dark scheme
// keeps the light one whole.
var looks = map[string]look{
	"ground":  {"margin:0;padding:0;background-color:#eef1f7;" + sans, "background-color:#0a0b0e"},
	"card":    {"max-width:1120px;background-color:#ffffff;border:1px solid #d8dde8;border-radius:14px;border-collapse:separate;", "background-color:#151821;border-color:#262b38"},
	"inner":   {"padding:22px 26px 24px;" + sans + "font-size:14px;line-height:21px;color:#2c3245;", "color:#c6cbd6"},
	"from":    {"font-size:13px;font-weight:600;color:#070912;", "color:#ffffff"},
	"live":    {"border:1px solid #975b00;border-radius:99px;padding:1px 10px;font-size:12px;font-weight:600;color:#975b00;white-space:nowrap;", "color:#ffb02e;border-color:#ffb02e"},
	"place":   {"border:1px solid #d8dde8;border-radius:99px;padding:1px 10px;font-size:12px;font-weight:600;color:#555d72;white-space:nowrap;", "color:#979eb0;border-color:#262b38"},
	"over":    {"margin:20px 0 0;font-size:14px;line-height:20px;color:#555d72;", "color:#979eb0"},
	"head":    {"margin:4px 0 0;" + serif + "font-weight:400;font-size:30px;line-height:36px;color:#070912;", "color:#ffffff"},
	"small":   {"font-size:26px;line-height:31px;", ""},
	"meta":    {"margin:10px 0 0;font-size:14px;line-height:21px;color:#2c3245;", "color:#c6cbd6"},
	"button":  {"background-color:#475fce;border-radius:8px;", ""},
	"press":   {"display:inline-block;padding:11px 20px;" + sans + "font-size:15px;line-height:17px;font-weight:600;color:#ffffff;text-decoration:none;", ""},
	"link":    {"color:#475fce;", "color:#93adff"},
	"callout": {"border-left:3px solid #975b00;background-color:#fbf5e9;padding:11px 14px;font-size:14px;line-height:21px;color:#2c3245;", "border-color:#ffb02e;background-color:#2a2318;color:#c6cbd6"},
	"warned":  {"font-weight:600;color:#975b00;", "color:#ffb02e"},
	"title":   {"margin:20px 0 8px;font-size:13px;line-height:16px;font-weight:600;color:#555d72;", "color:#979eb0"},
	"list":    {"border:1px solid #d8dde8;border-radius:10px;border-collapse:separate;", "border-color:#262b38"},
	"first":   {"", ""},
	"next":    {"border-top:1px solid #d8dde8;", "border-color:#262b38"},
	"row":     {"font-size:14px;line-height:25px;color:#2c3245;word-break:break-word;", "color:#c6cbd6"},
	"written": {"margin:0;font-size:14px;line-height:21px;color:#2c3245;", "color:#c6cbd6"},
	"closing": {"margin:14px 0 0;font-size:13px;line-height:20px;color:#555d72;", "color:#979eb0"},
	"under":   {"font-size:13px;line-height:20px;color:#555d72;", "color:#979eb0"},
	"strong":  {"font-weight:600;color:#070912;", "color:#ffffff"},
	"plain":   {"color:#070912;", "color:#ffffff"},
	"bold":    {"font-weight:600;", ""},
	"quiet":   {"color:#555d72;", "color:#979eb0"},
	"thing":   {"display:inline-block;background-color:#e7ebf3;border-radius:6px;padding:1px 8px 1px 6px;line-height:21px;font-weight:600;color:#070912;", "background-color:#262b38;color:#ffffff"},
	"bad":     {"color:#be392e;", "color:#ff7a70"},
	"warn":    {"color:#975b00;", "color:#ffb02e"},
	"good":    {"color:#137845;", "color:#2fd07a"},
	"blue":    {"color:#475fce;", "color:#93adff"},
	"s-bad":   {"border:1.5px solid #be392e;", "border-color:#ff7a70"},
	"s-warn":  {"border:1.5px solid #975b00;", "border-color:#ffb02e"},
	"s-good":  {"border:1.5px solid #137845;", "border-color:#2fd07a"},
	"s-blue":  {"border:1.5px solid #475fce;", "border-color:#93adff"},
	"s-quiet": {"border:1.5px solid #555d72;", "border-color:#979eb0"},
	"sign":    {"width:21px;height:21px;border-radius:6px;font-size:14px;line-height:20px;font-weight:700;text-align:center;", ""},
	"facts":   {"margin:22px 0 0;border-bottom:1px solid #d8dde8;", "border-color:#262b38"},
	"fact":    {"border-top:1px solid #d8dde8;padding:9px 12px 9px 0;line-height:17px;", "border-color:#262b38"},
	"foot":    {"margin:12px 0 0;font-size:12px;line-height:18px;color:#555d72;", "color:#979eb0"},
}

// wear is the attributes of a part that wears the named looks.
func wear(names ...string) template.HTMLAttr {
	var css strings.Builder
	for _, n := range names {
		css.WriteString(looks[n].light)
	}
	return template.HTMLAttr(`class="` + strings.Join(names, " ") + `" style="` + css.String() + `"`)
}

// darkCSS is the dark scheme, and a phone's narrower margins.
var darkCSS = func() template.CSS {
	names := make([]string, 0, len(looks))
	for n := range looks {
		names = append(names, n)
	}
	sort.Strings(names)
	var css strings.Builder
	css.WriteString(".in-dark{display:none}@media (max-width:480px){.outer{padding:10px 8px!important}.inner{padding:18px 16px 20px!important}.head{font-size:25px!important;line-height:30px!important}}@media (prefers-color-scheme:dark){.in-light{display:none!important}.in-dark{display:inline!important}")
	for _, n := range names {
		if d := looks[n].dark; d != "" {
			css.WriteString("." + n + "{" + strings.ReplaceAll(d, ";", "!important;") + "!important}")
		}
	}
	css.WriteString("}")
	return template.CSS(css.String())
}()

var letterHTML = template.Must(template.New("letter").Funcs(template.FuncMap{
	"wear": wear,
	"sign": func(a Act) string { return acts[a].Sign },
	"hue":  func(a Act) string { return acts[a].Tone },
	"cid":  func(id string) template.URL { return template.URL("cid:" + id) },
	"lines": func(s string) []string {
		return strings.Split(strings.TrimSpace(s), "\n")
	},
	"tone": func(t Tone) string {
		if t == Plain {
			return "plain"
		}
		return string(t)
	},
}).Parse(`{{define "spans"}}{{range $i, $s := .}}{{if $i}} {{end}}<span {{wear (tone .Tone)}}>{{if .Picture}}<img src="{{cid .Picture}}" width="15" height="15" alt="" {{if .Dark}}class="in-light" {{end}}style="vertical-align:-2px;margin-right:6px;border:0">{{end}}{{if .Dark}}<!--[if !mso]><!--><img src="{{cid .Dark}}" width="15" height="15" alt="" class="in-dark" style="display:none;vertical-align:-2px;margin-right:6px;border:0"><!--<![endif]-->{{end}}{{.Text}}</span>{{end}}{{end -}}
{{define "over"}}{{range $i, $s := .}}{{if $i}} {{end}}{{if .Tone}}<span {{wear (tone .Tone) "bold"}}>{{.Text}}</span>{{else}}{{.Text}}{{end}}{{end}}{{end -}}
{{define "text"}}{{range $i, $l := lines .}}{{if $i}}<br>{{end}}{{$l}}{{end}}{{end -}}
<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="color-scheme" content="light dark"><meta name="supported-color-schemes" content="light dark"><style>{{.CSS}}</style></head>
<body {{wear "ground"}}>
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" {{wear "ground"}}><tr><td align="center" class="outer" style="padding:22px 18px">
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" {{wear "card"}}><tr><td align="left" {{wear "inner"}}>
<table role="presentation" width="100%" cellpadding="0" cellspacing="0"><tr><td {{wear "from"}}>{{.From}}</td><td align="right">{{with .Place}}<span {{if .Live}}{{wear "live"}}>◆ {{else}}{{wear "place"}}>{{end}}{{.Name}}</span>{{end}}</td></tr></table>
{{if .Over}}<p {{wear "over"}}>{{template "over" .Over}}</p>{{end}}
<h1 {{if .Blocks}}{{wear "head"}}{{else}}{{wear "head" "small"}}{{end}}>{{.Headline}}</h1>
{{if or .By .Due}}<p {{wear "meta"}}>{{with .By}}Asked by {{.}}.{{end}}{{with .Due}} Decide by <span {{wear "strong"}}>{{.}}</span>.{{end}}</p>{{end}}
{{with .Text}}<p {{wear "meta"}}>{{template "text" .}}</p>{{end}}
{{with .Button}}<table role="presentation" cellpadding="0" cellspacing="0" style="margin:18px 0 0"><tr><td bgcolor="#475fce" {{wear "button"}}><a href="{{.URL}}" {{wear "press"}}>{{.Title}}</a></td></tr></table>{{end}}
{{if .Links}}<p {{wear "meta"}}>{{range $i, $l := .Links}}{{if $i}} · {{end}}<a href="{{$l.URL}}" {{wear "link"}}>{{$l.Title}}</a>{{end}}</p>{{end}}
{{range .Blocks}}{{if eq .Kind "callout"}}<table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="margin:22px 0 0"><tr><td {{wear "callout"}}>{{with .Title}}<span {{wear "warned"}}>{{.}}</span><br>{{end}}{{range $i, $l := .Lines}}{{if $i}}<br>{{end}}{{$l}}{{end}}</td></tr></table>
{{else}}{{if .Title}}<p {{wear "title"}}>{{.Title}}{{if .Count}} <span style="font-weight:400">{{.Count}}</span>{{end}}</p>{{end}}{{$said := "written"}}{{if not .Title}}{{$said = "closing"}}{{end}}{{range .Lines}}<p {{wear $said}}>{{.}}</p>{{end}}
{{if .Rows}}<table role="presentation" width="100%" cellpadding="0" cellspacing="0" {{wear "list"}}>{{range $i, $r := .Rows}}{{$edge := "next"}}{{if not $i}}{{$edge = "first"}}{{end}}<tr><td width="36" valign="top" {{wear $edge}}><table role="presentation" cellpadding="0" cellspacing="0" style="margin:11px 0 11px 14px;border-collapse:separate"><tr><td align="center" width="21" height="21" {{wear "sign" (hue .Act) (print "s-" (hue .Act))}}>{{sign .Act}}</td></tr></table></td><td valign="top" {{wear $edge "row"}}><div style="padding:11px 14px 11px 12px">{{template "spans" .Line}}{{with .Under}}<div {{wear "under"}}>{{.}}</div>{{end}}</div></td></tr>{{end}}</table>{{end}}{{if .More}}<p {{wear "meta"}}>And {{.More}} more.</p>{{end}}{{end}}{{end}}
{{if .Facts}}<table role="presentation" width="100%" cellpadding="0" cellspacing="0" {{wear "facts"}}>{{range .Facts}}<tr><td width="120" valign="top" {{wear "under" "fact"}}>{{.Name}}</td><td valign="top" {{wear "written" "fact"}}>{{template "text" .Value}}</td></tr>{{end}}</table>{{end}}
</td></tr></table>
<p align="center" {{wear "foot"}}>From {{.From}} through Dispatch, {{.When}}{{if .Answers}}<br>Reply to this mail to answer {{.From}}.{{end}}</p>
</td></tr></table>
</body></html>`))

// severityOver is the line over a headline that names no other: how bad it is.
var severityOver = map[string][]Span{
	"critical": {{Text: "Critical", Tone: Bad}},
	"warning":  {{Text: "Warning", Tone: Warn}},
	"info":     {{Text: "For your information", Tone: Hushed}},
}

// Mail is the letter a person is sent for the event, its times said in
// their zone. ack, when set, is the link that acknowledges the chain's page
// the letter was sent for. An event that brings its own page is sent as
// that page; the plain text stays the event's own words.
func Mail(e Event, ack string, loc *time.Location) Letter {
	when := e.At.In(zoneOr(loc)).Format("Jan 2 at 3:04 PM MST")
	b := e.Brief
	if b == nil {
		b = &Brief{}
	}
	by, due := b.asked(loc)
	over := b.Over
	if len(over) == 0 {
		over = severityOver[e.Severity]
	}
	text, facts := e.Text, letterFacts(e)
	if e.laid() {
		text, facts = "", nil
	}
	var button *Link
	links := e.Links
	switch {
	case ack != "":
		button = &Link{Title: "Acknowledge", URL: ack}
	case len(links) > 0:
		first := links[0]
		// A letter cannot act, so what may be done from a card is done where
		// its first link leads.
		if len(e.Actions) > 0 {
			first.Title = "Review and decide"
		}
		button, links = &first, links[1:]
	}
	from := Called(e.Producer)
	var buf bytes.Buffer
	_ = letterHTML.Execute(&buf, map[string]any{"CSS": darkCSS, "From": from, "Place": b.Place, "Over": over, "Headline": e.headline(), "By": by, "Due": due,
		"Text": text, "Button": button, "Links": links, "Blocks": b.Blocks, "Facts": facts, "When": when, "Answers": e.Answers})

	var t strings.Builder
	t.WriteString(e.Title + "\n\n")
	if h := e.headline(); h != e.Title {
		t.WriteString(h + "\n\n")
	}
	if due != "" {
		t.WriteString("Decide by " + due + "\n\n")
	}
	if e.laid() {
		t.WriteString(b.Words() + "\n\n")
	}
	if text != "" {
		t.WriteString(text + "\n\n")
	}
	for _, f := range facts {
		t.WriteString(f.Name + ": " + f.Value + "\n")
	}
	if len(facts) > 0 {
		t.WriteString("\n")
	}
	if ack != "" {
		t.WriteString("Acknowledge: " + ack + "\n")
	}
	for _, l := range e.Links {
		t.WriteString(l.Title + ": " + l.URL + "\n")
	}
	t.WriteString("\nFrom " + from + " through Dispatch, " + when + "\n")
	if e.Answers {
		t.WriteString("Reply to this mail to answer " + from + ".\n")
	}

	subject := e.Title
	switch e.Severity {
	case "critical":
		subject = "[critical] " + subject
	case "warning":
		subject = "[warning] " + subject
	}
	html, pictures := buf.String(), b.tiled()
	if e.Page != "" {
		html, pictures = e.Page, e.Pictures
	}
	return Letter{Subject: subject, HTML: html, Text: t.String(), Pictures: pictures}
}

func letterFacts(e Event) []Fact {
	facts := make([]Fact, 0, len(e.Facts)+2)
	if e.Entity != nil {
		name := e.Entity.Title
		if name == "" {
			name = e.Entity.Key
		}
		// A producer that says it in a fact of its own says it better.
		if !slices.ContainsFunc(e.Facts, func(f Fact) bool { return f.Value == name }) {
			facts = append(facts, Fact{Name: "About", Value: name})
		}
	}
	return append(facts, e.Facts...)
}

// WithAck is the event with a link that acknowledges its chain's page,
// first among its links, for a card.
func WithAck(e Event, ack string) Event {
	if ack == "" {
		return e
	}
	e.Links = append([]Link{{Title: "Acknowledge", URL: ack}}, e.Links...)
	return e
}
