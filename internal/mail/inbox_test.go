package mail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/orchard-suite/dispatch/internal/mail/mailtest"
)

func subjects(t *testing.T, box Inbox, cursor string) ([]string, string) {
	t.Helper()
	var got []string
	next, err := box.Read(t.Context(), cursor, func(it Item) error {
		raw, err := it.Raw(t.Context())
		if err != nil {
			return err
		}
		m, err := mail.ReadMessage(strings.NewReader(string(raw)))
		if err != nil {
			return err
		}
		body, _ := io.ReadAll(m.Body)
		got = append(got, it.Header.Get("Subject")+"/"+strings.TrimSpace(string(body)))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return got, next
}

func TestIMAPReadsWhatCameSinceAndMarksNothing(t *testing.T) {
	srv := mailtest.New(t)
	box, err := NewIMAP(srv.URL, "mx.example.com")
	if err != nil {
		t.Fatal(err)
	}
	box.TLS = srv.TLS
	srv.Deliver("From: ada@example.com", "Subject: old", "", "before the desk read")

	got, cursor := subjects(t, box, "")
	if len(got) != 0 {
		t.Fatalf("the first reading took mail that was already there: %v", got)
	}
	srv.Deliver("From: ada@example.com", "Subject: one", "", "1")
	srv.Deliver("From: ada@example.com", "Subject: two", "", "2")

	// A reading that fails part way goes on from there.
	broken := errors.New("the store is away")
	part, err := box.Read(t.Context(), cursor, func(it Item) error {
		if it.Header.Get("Subject") == "two" {
			return broken
		}
		return nil
	})
	if !errors.Is(err, broken) {
		t.Fatalf("read: %v", err)
	}
	got, cursor = subjects(t, box, part)
	if fmt.Sprint(got) != "[two/2]" {
		t.Errorf("after a failure: %v", got)
	}
	if got, _ = subjects(t, box, cursor); len(got) != 0 {
		t.Errorf("read twice: %v", got)
	}
	if n := srv.Unread(); n != 3 {
		t.Errorf("%d of 3 messages are still unread", n)
	}
}

func TestIMAPSignInKeepsThePasswordOut(t *testing.T) {
	srv := mailtest.New(t)
	box, _ := NewIMAP(strings.Replace(srv.URL, "app-pass", "wrong-pass", 1), "")
	box.TLS = srv.TLS
	if _, err := box.Read(t.Context(), "", nil); err == nil || strings.Contains(err.Error(), "wrong-pass") {
		t.Errorf("sign-in: %v", err)
	}
	for _, bad := range []string{"imap://u:p@h", "imaps://h", "imaps://u:se cret@%zz"} {
		if _, err := NewIMAP(bad, ""); err == nil || strings.Contains(err.Error(), "se cret") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if gmail, err := NewIMAP("imaps://u:p@imap.gmail.com", ""); err != nil || gmail.voucher != "mx.google.com" || gmail.port != "993" {
		t.Errorf("Gmail: %+v, %v", gmail, err)
	}
}

func TestGraphInboxFollowsTheDeltaAndStaysOnGraph(t *testing.T) {
	var mu sync.Mutex
	gone, away := false, false
	var asked []string
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/token") {
			_, _ = w.Write([]byte(`{"access_token":"graph-token","expires_in":3600}`))
			return
		}
		if r.Header.Get("Authorization") != "Bearer graph-token" || !strings.Contains(r.Header.Get("Prefer"), "ImmutableId") {
			w.WriteHeader(401)
			return
		}
		asked = append(asked, r.URL.RequestURI())
		const box = "/v1.0/users/desk@example.com"
		say := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch {
		case r.URL.Path == box+"/mailFolders/inbox/messages/delta":
			switch token := r.URL.Query().Get("$deltatoken"); {
			case token == "" && r.URL.Query().Get("$skiptoken") == "":
				if f := r.URL.Query().Get("$filter"); !strings.HasPrefix(f, "receivedDateTime ge ") || r.URL.Query().Get("changeType") != "created" {
					w.WriteHeader(400)
					return
				}
				say(map[string]any{"value": []any{}, "@odata.deltaLink": srv.URL + box + "/mailFolders/inbox/messages/delta?$deltatoken=d1"})
			case gone:
				gone = false
				w.WriteHeader(410)
			case away:
				say(map[string]any{"value": []any{}, "@odata.nextLink": "https://elsewhere.example.org/steal"})
			case token == "d1":
				say(map[string]any{"value": []any{map[string]any{"id": "m1"}, map[string]any{"id": "x", "@removed": map[string]string{"reason": "deleted"}}}, "@odata.nextLink": srv.URL + box + "/mailFolders/inbox/messages/delta?$skiptoken=s1"})
			default:
				say(map[string]any{"value": []any{map[string]any{"id": "m2"}}, "@odata.deltaLink": srv.URL + box + "/mailFolders/inbox/messages/delta?$deltatoken=d2"})
			}
		case strings.HasSuffix(r.URL.Path, "/$value"):
			_, _ = w.Write([]byte("Subject: x\r\n\r\nbody of " + strings.Split(r.URL.Path, "/")[5]))
		case strings.HasPrefix(r.URL.Path, box+"/messages/"):
			say(map[string]any{"internetMessageHeaders": []map[string]string{{"name": "Subject", "value": "s"}, {"name": "X-MS-Exchange-Organization-AuthAs", "value": "Internal"}}})
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "token")
	_ = os.WriteFile(file, []byte("workload-token"), 0o600)
	g, err := NewGraph(GraphConfig{AppID: "mail-app", TenantID: "tenant-1", TokenFile: file, From: "desk@example.com", LoginURL: srv.URL, GraphURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	g.UseClient(srv.Client())

	got, cursor := subjects(t, g, "")
	if len(got) != 0 {
		t.Fatalf("first reading: %v", got)
	}
	got, cursor = subjects(t, g, cursor)
	if fmt.Sprint(got) != "[s/body of m1 s/body of m2]" {
		t.Errorf("read %v", got)
	}
	_, _ = g.Read(context.Background(), cursor, func(it Item) error {
		if !g.Vouched(it.Header, "ada@example.com") {
			t.Error("a header's own case hid who Exchange let in")
		}
		return nil
	})
	gone = true
	if _, err := g.Read(t.Context(), cursor, func(Item) error { return nil }); err != nil {
		t.Errorf("a link Graph forgot: %v", err)
	}
	away = true
	if _, err := g.Read(t.Context(), cursor, func(Item) error { return nil }); err == nil || !strings.Contains(err.Error(), "somewhere else") {
		t.Errorf("a link away from Graph: %v", err)
	}
	for _, a := range asked {
		if strings.Contains(a, "steal") {
			t.Error("the token went elsewhere")
		}
	}
}

func TestLettersSayAMachineSentThemAndWhereToReply(t *testing.T) {
	l := letter
	l.ReplyTo, l.ID = "alerts+r1-code@example.com", "r1-code@example.com"

	f, tlsCfg := newFakeSMTP(t)
	s, _ := NewSMTP("smtp://user%40example.com:app%20pass@"+f.ln.Addr().String(), "alerts@example.com")
	s.TLS = tlsCfg
	if _, err := s.Send(t.Context(), "one@example.com", l); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	h := headers(t, strings.Split(strings.SplitN(f.data, "\r\n\r\n", 2)[0], "\r\n")...)
	f.mu.Unlock()
	if h.Get("Reply-To") != l.ReplyTo || h.Get("Message-Id") != "<r1-code@example.com>" || h.Get("Auto-Submitted") != "auto-generated" || Machine(h) == "" {
		t.Errorf("SMTP: %v", h)
	}

	var sent struct {
		Message struct {
			ReplyTo []struct {
				EmailAddress struct{ Address string }
			}
			InternetMessageHeaders []struct{ Name, Value string }
		}
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/token") {
			_, _ = w.Write([]byte(`{"access_token":"graph-token","expires_in":3600}`))
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&sent)
		w.WriteHeader(202)
	}))
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "token")
	_ = os.WriteFile(file, []byte("workload-token"), 0o600)
	g, _ := NewGraph(GraphConfig{AppID: "mail-app", TenantID: "tenant-1", TokenFile: file, From: "alerts@example.com", LoginURL: srv.URL, GraphURL: srv.URL})
	g.UseClient(srv.Client())
	if _, err := g.Send(t.Context(), "one@example.com", l); err != nil {
		t.Fatal(err)
	}
	if len(sent.Message.ReplyTo) != 1 || sent.Message.ReplyTo[0].EmailAddress.Address != l.ReplyTo {
		t.Errorf("Graph replies go to %+v", sent.Message.ReplyTo)
	}
	marked := mail.Header{}
	for _, x := range sent.Message.InternetMessageHeaders {
		if !strings.HasPrefix(strings.ToLower(x.Name), "x-") {
			t.Errorf("Graph refuses the header %s", x.Name)
		}
		marked[x.Name] = []string{x.Value}
	}
	if Machine(marked) == "" || marked.Get("X-Auto-Response-Suppress") != "All" {
		t.Errorf("Graph: %v", marked)
	}
}

func TestIMAPReadsAnInboxThatWasNumberedAgain(t *testing.T) {
	srv := mailtest.New(t)
	box, _ := NewIMAP(srv.URL, "")
	box.TLS = srv.TLS
	for range 3 {
		srv.Deliver("Subject: old", "", "x")
	}
	_, cursor := subjects(t, box, "")
	srv.Renumber()
	srv.Deliver("Subject: new", "", "y")
	if got, _ := subjects(t, box, cursor); fmt.Sprint(got) != "[new/y]" {
		t.Errorf("read %v", got)
	}
}
