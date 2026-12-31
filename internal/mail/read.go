package mail

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/emersion/go-message"
	// Mail in any character set reads as UTF-8.
	_ "github.com/emersion/go-message/charset"

	"github.com/orchard-suite/dispatch/internal/notice"
)

// What one message may bring. Words past MaxText come whole as a file.
const (
	MaxText  = 20000
	MaxFiles = 25
	maxParts = 200
	// wholeText is the file that holds words longer than MaxText.
	wholeText = "message.txt"
)

// Words is what a person wrote in one message: the subject's line, their
// text, and the files they sent with it.
type Words struct {
	Subject string
	Text    string
	Files   []notice.File
}

// Read is the words and files in a message. A reply has everything quoted
// from the mail it answers taken out; any mail has the signature its writer's
// program adds taken out. A picture that sat in what was taken out goes with
// it.
func Read(raw []byte, reply bool) (Words, error) {
	e, err := message.Read(bytes.NewReader(raw))
	if err != nil && !message.IsUnknownCharset(err) && !message.IsUnknownEncoding(err) {
		return Words{}, fmt.Errorf("the message could not be read: %w", err)
	}
	r := reader{reply: reply, shown: map[string]bool{}}
	if err := r.part(e, 0); err != nil {
		return Words{}, err
	}
	w := Words{Text: tidy(strings.Join(r.text, "\n\n"), reply)}
	w.Subject, err = e.Header.Text("Subject")
	if err != nil {
		w.Subject = e.Header.Get("Subject")
	}
	w.Subject = clip(strings.Join(strings.Fields(w.Subject), " "), 300)
	for _, f := range r.files {
		if f.cid != "" && f.inline && r.html && !r.shown[f.cid] {
			continue
		}
		if len(w.Files) == MaxFiles {
			return Words{}, fmt.Errorf("%w: more than %d files", ErrTooLarge, MaxFiles)
		}
		w.Files = append(w.Files, f.File)
	}
	if utf8.RuneCountInString(w.Text) > MaxText {
		w.Files = append(w.Files, file(wholeText, "text/plain; charset=utf-8", []byte(w.Text)))
		w.Text = clip(w.Text, MaxText)
	}
	return w, nil
}

// MarkQuoted is the files of the whole of a message, each marked that only
// its quoted words showed: said is the same message read as a reply. Words
// too long to carry come whole as a file, which is never marked.
func MarkQuoted(whole, said Words) []notice.File {
	files := slices.Clone(whole.Files)
	for i, f := range files {
		same := func(x notice.File) bool { return x.SHA256 == f.SHA256 }
		files[i].Quoted = f.Name != wholeText && !slices.ContainsFunc(said.Files, same)
	}
	return files
}

// reader collects a message's parts.
type reader struct {
	reply bool
	parts int
	text  []string
	html  bool
	shown map[string]bool
	files []found
}

type found struct {
	notice.File
	cid    string
	inline bool
}

func (r *reader) part(e *message.Entity, depth int) error {
	if r.parts++; r.parts > maxParts || depth > 20 {
		return errors.New("the message has too many parts")
	}
	kind, params, err := e.Header.ContentType()
	if err != nil || kind == "" {
		kind = "text/plain"
	}
	kind = strings.ToLower(kind)
	if parts := e.MultipartReader(); parts != nil {
		var children []*reader
		for {
			child, err := parts.NextPart()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil && !message.IsUnknownCharset(err) && !message.IsUnknownEncoding(err) {
				return fmt.Errorf("the message could not be read: %w", err)
			}
			into := r
			if kind == "multipart/alternative" {
				into = &reader{reply: r.reply, shown: r.shown}
				children = append(children, into)
			}
			if err := into.part(child, depth+1); err != nil {
				return err
			}
		}
		r.takeBest(children)
		return nil
	}
	disposition, dparams, _ := e.Header.ContentDisposition()
	name := dparams["filename"]
	if name == "" {
		name = params["name"]
	}
	body, err := io.ReadAll(io.LimitReader(e.Body, MaxMessage))
	if err != nil {
		return fmt.Errorf("the message could not be read: %w", err)
	}
	if name == "" && disposition != "attachment" {
		switch kind {
		case "text/plain":
			r.text = append(r.text, strings.ToValidUTF8(string(body), "�"))
			return nil
		case "text/html":
			text, shown := wordsOf(strings.ToValidUTF8(string(body), "�"), r.reply)
			r.text, r.html = append(r.text, text), true
			for _, cid := range shown {
				r.shown[cid] = true
			}
			return nil
		}
	}
	if len(body) == 0 {
		return nil
	}
	if name == "" {
		name = "file"
		if ends, _ := mime.ExtensionsByType(kind); len(ends) > 0 {
			name += ends[0]
		}
	}
	r.files = append(r.files, found{File: file(name, kind, body), cid: strings.Trim(strings.TrimSpace(e.Header.Get("Content-Id")), "<>"), inline: disposition != "attachment"})
	return nil
}

// takeBest keeps one of a message's alternatives: the HTML one, which says
// what is quoted and what is a signature, or else the last with words.
func (r *reader) takeBest(children []*reader) {
	var best *reader
	for _, c := range children {
		r.files = append(r.files, c.files...)
		if len(c.text) > 0 && (best == nil || c.html || !best.html) {
			best = c
		}
	}
	if best != nil {
		r.text, r.html = append(r.text, best.text...), r.html || best.html
	}
}

// file is one file as it is handed on: its name with no path in it, and a
// type that says no more than its bytes do when the sender gave none.
func file(name, kind string, data []byte) notice.File {
	name = path.Base(strings.ReplaceAll(name, `\`, "/"))
	name = strings.TrimSpace(strings.Map(func(c rune) rune {
		if unicode.IsControl(c) || c == '/' || c == unicode.ReplacementChar {
			return -1
		}
		return c
	}, name))
	if name == "" || name == "." || name == ".." {
		name = "file"
	}
	if kind == "application/octet-stream" {
		kind = http.DetectContentType(data)
	}
	sum := sha256.Sum256(data)
	return notice.File{Name: clip(name, 200), Type: kind, Size: len(data), SHA256: hex.EncodeToString(sum[:]), Data: data}
}

// clip is at most n characters of s.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

var (
	// wrote is the line a mail program puts over what it quotes, in the
	// words of a few languages.
	wrote = regexp.MustCompile(`(?i)^(on|le|am|el|il|op|em|den)\b.{6,300}\b(wrote|a écrit|schrieb.{0,120}|escribió|ha scritto|schreef.{0,120}|escreveu|skrev.{0,120})\s*:\s*$`)
	// original is a rule over a whole message quoted beneath.
	original = regexp.MustCompile(`(?i)^\s*(-{2,}\s*(original message|forwarded message|reply above this line)\s*-{2,}|_{20,})\s*$`)
	header   = regexp.MustCompile(`(?i)^\s*\*?(from|sent|date|to|cc|subject)\*?:\*?\s`)
	phone    = regexp.MustCompile(`(?i)^\s*(sent from (my |outlook|mail for|yahoo|proton|the )[^\n]{0,60}|get outlook for (ios|android)[^\n]{0,80})\s*$`)
	blanks   = regexp.MustCompile(`\n{3,}`)
)

// tidy is the words a person wrote in text: without its signature and, for a
// reply, without what it quotes. Words written between quoted lines stay.
func tidy(text string, reply bool) string {
	text = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u00a0", " ", "\u200b", "", "\ufeff", "").Replace(text)
	lines := strings.Split(text, "\n")
	var out []string
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		bare := strings.TrimSpace(line)
		if bare == "--" {
			break
		}
		if reply {
			if original.MatchString(line) || headerBlock(lines[i:]) {
				break
			}
			if n := attribution(lines[i:]); n > 0 {
				if quotedNext(lines[i+n:]) {
					i += n - 1
					continue
				}
				break
			}
			if strings.HasPrefix(bare, ">") {
				continue
			}
		}
		if phone.MatchString(line) {
			continue
		}
		out = append(out, strings.TrimRight(line, " \t"))
	}
	return strings.TrimSpace(blanks.ReplaceAllString(strings.Join(out, "\n"), "\n\n"))
}

// attribution is how many lines the "On <day>, <who> wrote:" at the top of
// lines takes, 0 for none: a long one is wrapped.
func attribution(lines []string) int {
	joined := ""
	for n := 1; n <= 3 && n <= len(lines); n++ {
		line := strings.TrimSpace(lines[n-1])
		if line == "" {
			return 0
		}
		joined = strings.TrimSpace(joined + " " + line)
		if wrote.MatchString(joined) && strings.ContainsAny(joined, "0123456789") {
			return n
		}
	}
	return 0
}

// quotedNext says whether the next words are quoted line by line.
func quotedNext(lines []string) bool {
	for _, l := range lines {
		if l = strings.TrimSpace(l); l != "" {
			return strings.HasPrefix(l, ">")
		}
	}
	return false
}

// headerBlock says whether lines start with the headers Outlook writes over
// what it quotes: From, and two more of its kind right under it.
func headerBlock(lines []string) bool {
	if !header.MatchString(lines[0]) || !strings.HasPrefix(strings.ToLower(strings.TrimLeft(lines[0], " \t*")), "from") {
		return false
	}
	n := 0
	for _, l := range lines[1:min(len(lines), 7)] {
		if header.MatchString(l) {
			n++
		}
	}
	return n >= 2
}
