package mail

import (
	"net/mail"
	"strings"

	"golang.org/x/net/publicsuffix"
)

// result is one method's result in an Authentication-Results header: dkim,
// pass, and its properties, such as header.from.
type result struct {
	method, value string
	props         map[string]string
}

// authResults reads one Authentication-Results header (RFC 8601): the name
// of the service that wrote it, "" when it wrote none, as Exchange Online
// does not, and its results.
func authResults(header string) (service string, results []result) {
	for i, part := range strings.Split(uncommented(header), ";") {
		words := strings.Fields(part)
		if len(words) == 0 {
			continue
		}
		method, value, ok := strings.Cut(strings.ToLower(words[0]), "=")
		if !ok {
			if i == 0 {
				service = strings.ToLower(words[0])
			}
			continue
		}
		r := result{method: method, value: value, props: map[string]string{}}
		for _, w := range words[1:] {
			if k, v, ok := strings.Cut(w, "="); ok {
				r.props[strings.ToLower(k)] = strings.ToLower(strings.Trim(v, `"<>`))
			}
		}
		results = append(results, r)
	}
	return service, results
}

// uncommented is a header without its comments and quoted strings, either of
// which may hold a sender's own words and a separator.
func uncommented(s string) string {
	var b strings.Builder
	depth, quoted := 0, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && (quoted || depth > 0):
			i++
		case quoted:
			quoted = c != '"'
		case c == '"' && depth == 0:
			quoted = true
		case c == '(':
			depth++
		case c == ')' && depth > 0:
			depth--
		case depth == 0:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// passes says whether the results vouch for a From address: DMARC passed for
// its domain, or its domain publishes no DMARC and a DKIM signature or SPF
// passed for the same organization's domain.
func passes(results []result, from string) bool {
	domain := domainOf(from)
	if domain == "" {
		return false
	}
	aligned := false
	for _, r := range results {
		switch r.method {
		case "dmarc":
			if of := r.props["header.from"]; of != "" && of != domain {
				return false
			}
			switch r.value {
			case "pass":
				return true
			case "none", "bestguesspass":
			default:
				return false
			}
		case "dkim":
			of := r.props["header.d"]
			if of == "" {
				of = domainOf(r.props["header.i"])
			}
			aligned = aligned || r.value == "pass" && sameOrganization(of, domain)
		case "spf":
			of := r.props["smtp.mailfrom"]
			if strings.Contains(of, "@") {
				of = domainOf(of)
			}
			aligned = aligned || r.value == "pass" && sameOrganization(of, domain)
		}
	}
	return aligned
}

func domainOf(address string) string {
	at := strings.LastIndex(address, "@")
	if at < 0 {
		return ""
	}
	return strings.ToLower(address[at+1:])
}

// sameOrganization is DMARC's relaxed alignment: both names are under one
// registered domain.
func sameOrganization(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	of, err := publicsuffix.EffectiveTLDPlusOne(a)
	if err != nil {
		return false
	}
	other, err := publicsuffix.EffectiveTLDPlusOne(b)
	return err == nil && of == other
}

// Vouched trusts the first Authentication-Results in the message, and only
// when the account's own mail service signed it: a service writes its
// header above whatever the sender put there.
func (m *IMAP) Vouched(h mail.Header, from string) bool {
	lines := h["Authentication-Results"]
	if m.voucher == "" || len(lines) == 0 {
		return false
	}
	service, results := authResults(lines[0])
	return service == m.voucher && passes(results, from)
}

// exchangeAuthAs is how Exchange says a message was let in: Internal for one
// its own people sent, signed in. Exchange strips it from mail that comes in
// from outside and writes its own.
const exchangeAuthAs = "X-Ms-Exchange-Organization-Authas"

// Vouched trusts what Exchange wrote: its own people's mail, and mail from
// outside whose results, first in the message, pass. A rule that sends mail
// on is one of its own people too, so Internal on that mail says who sent it
// on and not who wrote it: the writer is vouched for only when nothing says
// the mail ever came in from outside.
func (g *Graph) Vouched(h mail.Header, from string) bool {
	as := h[exchangeAuthAs]
	if len(as) != 1 {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(as[0]), "Internal") {
		return !sentOn(h) || neverOutside(h, from)
	}
	lines := h["Authentication-Results"]
	if len(lines) == 0 {
		return false
	}
	service, results := authResults(lines[0])
	return service == "" && passes(results, from)
}

// sentOn says whether anything in the message says a mailbox sent it on.
func sentOn(h mail.Header) bool {
	return len(h["Resent-From"]) > 0 || len(h["X-Ms-Exchange-Inbox-Rules-Loop"]) > 0 || redirected(h)
}

// exchangeService is the name Exchange puts on some of the results it writes
// on its own people's mail; on the rest it puts none.
const exchangeService = "mx.microsoft.com"

// neverOutside says whether a message was written and sent on inside
// Exchange. Exchange checks mail that comes in from outside and writes what
// it found, and seals it; on its own people's mail it writes that there was
// nothing to check. A sender can add such lines but never take one away, so
// one line that says otherwise is enough.
func neverOutside(h mail.Header, from string) bool {
	for _, name := range []string{"Arc-Authentication-Results", "Arc-Seal", "Received-Spf"} {
		if len(h[name]) > 0 {
			return false
		}
	}
	lines := h["Authentication-Results"]
	for _, line := range lines {
		service, results := authResults(line)
		if service != "" && service != exchangeService || len(results) == 0 {
			return false
		}
		for _, r := range results {
			if r.value != "none" || r.method != "dkim" && r.method != "dmarc" {
				return false
			}
			if of := r.props["header.from"]; of != "" && of != domainOf(from) {
				return false
			}
		}
	}
	return len(lines) > 0
}
