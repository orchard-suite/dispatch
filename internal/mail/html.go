package mail

import (
	"regexp"
	"slices"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

var (
	spaces = regexp.MustCompile(`[ \t\r\n\f]+`)
	// rule is the line Outlook draws over the mail it quotes.
	rule = regexp.MustCompile(`(?i)border-top:\s*solid\s+#(e1e1e1|b5c4df)`)
)

// Marks mail programs put on what is not new, by class and by id.
var (
	quoteClasses     = []string{"gmail_attr", "yahoo_quoted", "moz-cite-prefix", "protonmail_quote", "zmail_extra"}
	quoteStarts      = []string{"appendonsend", "divrplyfwdmsg", "x_divrplyfwdmsg", "mail-editor-reference-message-container"}
	signatureClasses = []string{"gmail_signature", "gmail_signature_prefix", "moz-signature", "protonmail_signature_block"}
	signatureIDs     = []string{"signature", "x_signature", "ms-outlook-mobile-signature", "applemailsignature", "applelinespacesignature"}
)

// wordsOf is an HTML body as plain text, without the signature its program
// marked and, for a reply, without what it marked as quoted; and the content
// ids of the pictures that text showed.
func wordsOf(body string, reply bool) (text string, shown []string) {
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return "", nil
	}
	w := walker{reply: reply}
	w.node(doc)
	return w.b.String(), w.shown
}

type walker struct {
	reply bool
	// done is set at the start of a quoted message that runs to the end.
	done  bool
	pre   int
	b     strings.Builder
	shown []string
}

func (w *walker) node(n *html.Node) {
	if w.done {
		return
	}
	switch n.Type {
	case html.TextNode:
		if w.pre > 0 {
			w.b.WriteString(n.Data)
			return
		}
		s := spaces.ReplaceAllString(n.Data, " ")
		if w.fresh() {
			s = strings.TrimPrefix(s, " ")
		}
		w.b.WriteString(s)
		return
	case html.ElementNode:
	default:
		w.children(n)
		return
	}
	switch n.DataAtom {
	case atom.Style, atom.Script, atom.Head, atom.Title, atom.Template, atom.Noscript:
		return
	case atom.Br:
		w.b.WriteString("\n")
		return
	case atom.Img:
		if cid, ok := strings.CutPrefix(attr(n, "src"), "cid:"); ok {
			w.shown = append(w.shown, cid)
		}
		return
	}
	classes, id := strings.Fields(strings.ToLower(attr(n, "class"))), strings.ToLower(attr(n, "id"))
	if marked(classes, signatureClasses) || slices.Contains(signatureIDs, id) {
		return
	}
	if w.reply {
		if slices.Contains(quoteStarts, id) || n.DataAtom == atom.Div && rule.MatchString(attr(n, "style")) {
			w.done = true
			return
		}
		// Gmail puts answers written between quoted lines beside its quotes,
		// inside one gmail_quote block, so only the quotes in it go.
		if marked(classes, quoteClasses) || n.DataAtom == atom.Blockquote && (strings.EqualFold(attr(n, "type"), "cite") || marked(classes, []string{"gmail_quote"})) {
			return
		}
	}
	switch n.DataAtom {
	case atom.P, atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6, atom.Ul, atom.Ol, atom.Table, atom.Blockquote:
		w.line()
		w.children(n)
		w.line()
		if n.DataAtom == atom.P && attr(n, "class") != "MsoNormal" {
			w.b.WriteString("\n")
		}
	case atom.Div, atom.Tr, atom.Section, atom.Article, atom.Header, atom.Footer:
		w.line()
		w.children(n)
		w.line()
	case atom.Li:
		w.line()
		w.b.WriteString("- ")
		w.children(n)
		w.line()
	case atom.Td, atom.Th:
		w.children(n)
		w.b.WriteString(" ")
	case atom.Pre:
		w.line()
		w.pre++
		w.children(n)
		w.pre--
		w.line()
	case atom.A:
		from := w.b.Len()
		w.children(n)
		said, to := strings.TrimSpace(w.b.String()[from:]), attr(n, "href")
		if (strings.HasPrefix(to, "https://") || strings.HasPrefix(to, "http://")) && said != "" && strings.TrimRight(said, "/") != strings.TrimRight(to, "/") {
			w.b.WriteString(" (" + to + ")")
		}
	default:
		w.children(n)
	}
}

func (w *walker) children(n *html.Node) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		w.node(c)
	}
}

// fresh says whether the text is at the start of a line.
func (w *walker) fresh() bool {
	s := w.b.String()
	return s == "" || s[len(s)-1] == '\n'
}

// line starts a new line, unless the text is at the start of one.
func (w *walker) line() {
	if !w.fresh() {
		w.b.WriteString("\n")
	}
}

func attr(n *html.Node, name string) string {
	for _, a := range n.Attr {
		if a.Key == name {
			return a.Val
		}
	}
	return ""
}

func marked(classes, marks []string) bool {
	return slices.ContainsFunc(classes, func(c string) bool { return slices.Contains(marks, strings.TrimPrefix(c, "x_")) })
}
