package mail

import (
	"net/mail"
	"slices"
	"strings"
	"testing"
)

func eml(lines ...string) []byte { return []byte(strings.Join(lines, "\r\n")) }

func TestReadKeepsOnlyTheNewWordsOfAReply(t *testing.T) {
	html := func(body string) []byte {
		return eml("From: ada@example.com", "Subject: Re: x", "MIME-Version: 1.0", "Content-Type: text/html; charset=utf-8", "", body)
	}
	plain := func(body ...string) []byte {
		return eml(append([]string{"From: ada@example.com", "Subject: Re: x", ""}, body...)...)
	}
	for name, c := range map[string]struct {
		raw  []byte
		want string
	}{
		"Gmail":                             {html(`<div dir="ltr">Yes, go ahead.<div><br></div><div>Tuesday is <b>fine</b>.</div><span class="gmail_signature_prefix">-- </span><br><div class="gmail_signature">Ada Example<br>Platform</div></div><br><div class="gmail_quote gmail_quote_container"><div class="gmail_attr">On Tue, Dec 1, 2026 at 9:00 AM Dispatch &lt;desk@example.com&gt; wrote:<br></div><blockquote class="gmail_quote" style="margin:0">May we restart beacon?</blockquote></div>`), "Yes, go ahead.\n\nTuesday is fine."},
		"Gmail, answered between the lines": {html(`<div class="gmail_quote"><div class="gmail_attr">On Tue, Dec 1, 2026 Dispatch wrote:</div><blockquote class="gmail_quote">Which day?</blockquote><div>Tuesday.</div><blockquote class="gmail_quote">Which host?</blockquote><div>beacon-1.</div></div>`), "Tuesday.\nbeacon-1."},
		"Outlook on the web":                {html(`<div>Approved.</div><div id="Signature">Ada<br>Platform</div><div id="appendonsend"></div><hr><div id="divRplyFwdMsg"><b>From:</b> desk@example.com<br><b>Sent:</b> Tuesday</div><div>May we?</div>`), "Approved."},
		"Outlook on the desktop":            {html(`<div class="WordSection1"><p class="MsoNormal">Approved.</p><p class="MsoNormal">&nbsp;</p><div><div style="border:none;border-top:solid #E1E1E1 1.0pt;padding:3.0pt 0in 0in 0in"><p class="MsoNormal"><b>From:</b> desk@example.com</p></div></div><p class="MsoNormal">May we?</p></div>`), "Approved."},
		"Apple Mail":                        {html(`Looks right to me.<br><br><div id="AppleMailSignature">Sent from my iPhone</div><div><br><blockquote type="cite">On Dec 1, 2026, at 9:00 AM, Dispatch &lt;desk@example.com&gt; wrote:<br>May we?</blockquote></div>`), "Looks right to me."},
		"plain, quoted beneath":             {plain("Yes.", "", "Sent from my iPhone", "", "On Tue, Dec 1, 2026 at 9:00 AM Dispatch", "<desk@example.com> wrote:", "", "> May we?", "> Today?"), "Yes."},
		"plain, answered between the lines": {plain("On Tue, Dec 1, 2026, Dispatch wrote:", "> Which day?", "Tuesday.", "> Which host?", "beacon-1."), "Tuesday.\nbeacon-1."},
		"plain, Outlook's headers":          {plain("Yes.", "", "From: Dispatch <desk@example.com>", "Sent: Tuesday, December 1, 2026 9:00 AM", "To: Ada", "Subject: May we?", "", "May we?"), "Yes."},
		"plain, a signature":                {plain("Yes.", "-- ", "Ada", "Platform"), "Yes."},
		"plain, words that look like it":    {plain("On call moved.", "From: here on, use beacon-2.", "Nobody wrote: anything."), "On call moved.\nFrom: here on, use beacon-2.\nNobody wrote: anything."},
		"nothing new":                       {plain("On Tue, Dec 1, 2026, Dispatch wrote:", "> May we?"), ""},
	} {
		got, err := Read(c.raw, true)
		if err != nil || got.Text != c.want {
			t.Errorf("%s: %q, %v; want %q", name, got.Text, err, c.want)
		}
	}
}

func TestReadKeepsWhatAFreshMailForwards(t *testing.T) {
	got, err := Read(eml("From: ada@example.com", "Subject: =?utf-8?q?Printer_caf=C3=A9?=", "", "Can you look?", "", "---------- Forwarded message ----------", "From: Bo", "It is jammed.", "-- ", "Ada"), false)
	if err != nil || got.Subject != "Printer café" || !strings.Contains(got.Text, "It is jammed.") || strings.Contains(got.Text, "Ada") {
		t.Errorf("%+v, %v", got, err)
	}
}

func TestReadKeepsFilesAndLeavesSignaturePictures(t *testing.T) {
	raw := eml("From: ada@example.com", "Subject: x", "MIME-Version: 1.0", `Content-Type: multipart/mixed; boundary="m"`, "",
		"--m", `Content-Type: multipart/related; boundary="r"`, "",
		"--r", `Content-Type: multipart/alternative; boundary="a"`, "",
		"--a", "Content-Type: text/plain", "", "See the picture. [cid:shot]",
		"--a", "Content-Type: text/html", "", `<p>See the picture.</p><img src="cid:shot"><div class="gmail_signature"><img src="cid:logo"></div>`,
		"--a--",
		"--r", "Content-Type: image/png", "Content-ID: <shot>", `Content-Disposition: inline; filename="shot.png"`, "Content-Transfer-Encoding: base64", "", "c2hvdA==",
		"--r", "Content-Type: image/png", "Content-ID: <logo>", `Content-Disposition: inline; filename="logo.png"`, "Content-Transfer-Encoding: base64", "", "bG9nbw==",
		"--r--",
		"--m", "Content-Type: application/pdf", `Content-Disposition: attachment; filename="../../etc/plan.pdf"`, "Content-Transfer-Encoding: base64", "", "JVBERg==",
		"--m--", "")
	got, err := Read(raw, true)
	if err != nil {
		t.Fatal(err)
	}
	if got.Text != "See the picture." {
		t.Errorf("text %q", got.Text)
	}
	if len(got.Files) != 2 || got.Files[0].Name != "shot.png" || string(got.Files[0].Data) != "shot" || got.Files[1].Name != "plan.pdf" || got.Files[1].Type != "application/pdf" || got.Files[1].Size != 4 {
		t.Errorf("files %+v", got.Files)
	}
}

func TestReadGivesWordsTooLongAsAFile(t *testing.T) {
	got, err := Read(eml("From: ada@example.com", "", strings.Repeat("word ", 6000)), true)
	if err != nil || len([]rune(got.Text)) != MaxText || len(got.Files) != 1 || got.Files[0].Name != "message.txt" || got.Files[0].Size < 29000 {
		t.Errorf("%d characters, %+v, %v", len(got.Text), len(got.Files), err)
	}
}

func headers(t *testing.T, lines ...string) mail.Header {
	t.Helper()
	m, err := mail.ReadMessage(strings.NewReader(strings.Join(lines, "\r\n") + "\r\n\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	return m.Header
}

func TestMachineMailIsKnown(t *testing.T) {
	const person = "From: ada@example.com"
	for line, machine := range map[string]bool{
		"Auto-Submitted: auto-replied":                          true,
		"Auto-Submitted: auto-generated (vacation)":             true,
		"Auto-Submitted: no":                                    false,
		"X-Dispatch: notice":                                    true,
		"X-Autoreply: yes":                                      true,
		"Precedence: bulk":                                      true,
		"Return-Path: <>":                                       true,
		"Return-Path: <ada@example.com>":                        false,
		"Content-Type: multipart/report; boundary=x":            true,
		"List-Unsubscribe: <https://news.example.com/u>":        true,
		"List-Post: <mailto:team@example.com>":                  false,
		"X-Auto-Response-Suppress: OOF":                         false,
		"List-Id: news\r\nList-Post: NO":                        true,
		"Precedence: list\r\nList-Post: <mailto:t@example.com>": false,
	} {
		if got := Machine(headers(t, person, line)); (got != "") != machine {
			t.Errorf("%q: %q", line, got)
		}
	}
	// A person's mail that an Exchange rule sent on carries Exchange's own mark; a machine's keeps the machine's too.
	const rule = "Resent-From: <help@example.com>\r\nX-MS-Exchange-Generated-Message-Source: Mailbox Rules Agent\r\nAuto-Submitted: auto-generated"
	for line, machine := range map[string]bool{
		rule: false,
		rule + "\r\nAuto-Submitted: auto-generated":                         true,
		rule + "\r\nAuto-Submitted: auto-replied":                           true,
		rule + "\r\nX-Dispatch: notice":                                     true,
		"Resent-From: <help@example.com>\r\nAuto-Submitted: auto-generated": true,
	} {
		if got := Machine(headers(t, person, line)); (got != "") != machine {
			t.Errorf("%q: %q", line, got)
		}
	}
	if to := Recipients(headers(t, person, "To: <old-help@example.net>", rule)); !slices.Contains(to, "help@example.com") {
		t.Errorf("mail to another address of a mailbox that redirects came to %v", to)
	}
	if Machine(headers(t, "From: MAILER-DAEMON@example.com")) == "" {
		t.Error("a mail system's own mail is not known")
	}
}

func TestVouchedTrustsOnlyTheMailServicesOwnWord(t *testing.T) {
	box := newIMAP("imap.example.com", "993", "u", "p", "mx.example.com")
	const real = "Authentication-Results: mx.example.com; "
	for name, c := range map[string]struct {
		lines []string
		want  bool
	}{
		"DMARC passed":                    {[]string{real + "dkim=pass header.i=@example.com; spf=pass smtp.mailfrom=ada@example.com; dmarc=pass (p=NONE) header.from=example.com"}, true},
		"DMARC failed":                    {[]string{real + "spf=pass smtp.mailfrom=ada@example.com; dmarc=fail (p=NONE) header.from=example.com"}, false},
		"passed for another domain":       {[]string{real + "dmarc=pass header.from=example.org"}, false},
		"no DMARC, signed by the domain":  {[]string{real + "dkim=pass header.i=@mail.example.com header.s=s1"}, true},
		"no DMARC, signed by another":     {[]string{real + "dkim=pass header.i=@example.org; spf=pass smtp.mailfrom=x@example.org"}, false},
		"SPF from the domain":             {[]string{real + "dkim=none; spf=pass smtp.mailfrom=bounce@example.com"}, true},
		"nothing":                         {nil, false},
		"another service's word":          {[]string{"Authentication-Results: mx.example.org; dmarc=pass header.from=example.com"}, false},
		"forged beneath the real one":     {[]string{real + "dmarc=fail header.from=example.com", real + "dmarc=pass header.from=example.com"}, false},
		"forged inside a comment":         {[]string{real + "spf=fail (; dmarc=pass header.from=example.com) smtp.mailfrom=x@example.org"}, false},
		"the service's name in a comment": {[]string{"Authentication-Results: evil.example.org (mx.example.com); dmarc=pass header.from=example.com"}, false},
	} {
		if got := box.Vouched(headers(t, append(c.lines, "From: ada@example.com")...), "ada@example.com"); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	if newIMAP("h", "993", "u", "p", "").Vouched(headers(t, real+"dmarc=pass header.from=example.com"), "ada@example.com") {
		t.Error("an inbox whose service is not named vouched")
	}

	g := &Graph{}
	const as = "X-MS-Exchange-Organization-AuthAs: "
	const sent = "Resent-From: <help@example.com>"
	const inside = "Authentication-Results: dkim=none (message not signed) header.d=none;dmarc=none action=none header.from=example.com;"
	const named = "Authentication-Results: mx.microsoft.com 1; dkim=none (message not signed) header.d=none; dmarc=none action=none header.from=example.com"
	pass := "Authentication-Results: spf=pass (sender IP is 192.0.2.1) smtp.mailfrom=example.com; dkim=pass (signature was verified) header.d=example.com;dmarc=pass action=none header.from=example.com;compauth=pass reason=100"
	for name, c := range map[string]struct {
		lines []string
		want  bool
	}{
		"its own people":            {[]string{as + "Internal"}, true},
		"outside, passed":           {[]string{as + "Anonymous", pass}, true},
		"outside, failed":           {[]string{as + "Anonymous", strings.ReplaceAll(pass, "dmarc=pass", "dmarc=fail")}, false},
		"not let in by Exchange":    {[]string{pass}, false},
		"two words on who it is":    {[]string{as + "Anonymous", as + "Internal"}, false},
		"best guess without policy": {[]string{as + "Anonymous", strings.ReplaceAll(pass, "dmarc=pass", "dmarc=bestguesspass")}, true},
		// Mail a rule sent on is Internal whoever wrote it: its writer is vouched for only when nothing says it came in from outside.
		"sent on, written inside":      {[]string{as + "Internal", sent, inside, inside}, true},
		"sent on, Exchange named":      {[]string{as + "Internal", sent, named, inside}, true},
		"sent on, named and checked":   {[]string{as + "Internal", sent, named, "Authentication-Results: mx.microsoft.com 1; spf=fail smtp.mailfrom=example.org; dkim=none; dmarc=fail header.from=example.com"}, false},
		"sent on, another service":     {[]string{as + "Internal", sent, "Authentication-Results: mx.example.org 1; dkim=none; dmarc=none"}, false},
		"sent on, nothing said":        {[]string{as + "Internal", sent}, false},
		"sent on, forged outside":      {[]string{as + "Internal", sent, inside, "Authentication-Results: spf=fail smtp.mailfrom=example.org; dkim=none (message not signed) header.d=none;dmarc=fail action=oreject header.from=example.com"}, false},
		"sent on, checked outside":     {[]string{as + "Internal", sent, inside, "Authentication-Results: spf=pass smtp.mailfrom=example.org; dkim=none; dmarc=none action=none header.from=example.com"}, false},
		"sent on, sealed outside":      {[]string{as + "Internal", sent, inside, "ARC-Seal: i=1; a=rsa-sha256; cv=none; d=microsoft.com"}, false},
		"sent on, another writer":      {[]string{as + "Internal", sent, "Authentication-Results: dkim=none (message not signed) header.d=none;dmarc=none action=none header.from=example.org"}, false},
		"sent on, let in from outside": {[]string{as + "Internal", "X-MS-Exchange-Inbox-Rules-Loop: help@example.com", inside, "Received-SPF: Fail (protection.outlook.com)"}, false},
	} {
		if got := g.Vouched(headers(t, append(c.lines, "From: ada@example.com")...), "ada@example.com"); got != c.want {
			t.Errorf("Exchange, %s: %v", name, got)
		}
	}
}

func TestFromIsOneAddress(t *testing.T) {
	if got, err := From(headers(t, "From: Ada <Ada@Example.com>")); err != nil || got != "ada@example.com" {
		t.Errorf("%q, %v", got, err)
	}
	for _, lines := range [][]string{{"Subject: x"}, {"From: a@example.com, b@example.com"}, {"From: a@example.com", "From: b@example.com"}} {
		if got, err := From(headers(t, lines...)); err == nil {
			t.Errorf("%v is from %q", lines, got)
		}
	}
}
