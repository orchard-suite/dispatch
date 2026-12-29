package mail

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	netmail "net/mail"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orchard-suite/dispatch/internal/notice"
)

var png = []byte("\x89PNG\r\n\x1a\nnot really a picture, but bytes")

var pictured = notice.Letter{Subject: "Edition 3", HTML: `<p>Score</p><img src="cid:chart-1@orrery" alt="Score">`, Text: "Edition 3",
	Pictures: []notice.Picture{{ID: "chart-1@orrery", Type: "image/png", Data: png}}}

// TestSMTPSendsPicturesBesideTheirPage holds the letter to the MIME every
// mail client reads inline: the plain text, then the HTML and its pictures
// in one related part, each picture by its content id.
func TestSMTPSendsPicturesBesideTheirPage(t *testing.T) {
	s := &SMTP{from: "alerts@example.com"}
	msg, err := netmail.ReadMessage(bytes.NewReader(s.message("one@example.com", pictured)))
	if err != nil {
		t.Fatal(err)
	}
	kind, params, _ := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if kind != "multipart/alternative" {
		t.Fatalf("top part %s", kind)
	}
	alt := multipart.NewReader(msg.Body, params["boundary"])
	text, _ := alt.NextPart()
	if !strings.HasPrefix(text.Header.Get("Content-Type"), "text/plain") {
		t.Fatalf("first part %s", text.Header.Get("Content-Type"))
	}
	rel, _ := alt.NextPart()
	kind, params, _ = mime.ParseMediaType(rel.Header.Get("Content-Type"))
	if kind != "multipart/related" || params["type"] != "text/html" {
		t.Fatalf("second part %s", rel.Header.Get("Content-Type"))
	}
	parts := multipart.NewReader(rel, params["boundary"])
	html, _ := parts.NextPart()
	body, _ := io.ReadAll(html)
	if !strings.HasPrefix(html.Header.Get("Content-Type"), "text/html") || !strings.Contains(string(body), "cid:chart-1@orrery") {
		t.Fatalf("html part %s: %s", html.Header.Get("Content-Type"), body)
	}
	pic, _ := parts.NextPart()
	got, _ := io.ReadAll(base64.NewDecoder(base64.StdEncoding, pic))
	if pic.Header.Get("Content-ID") != "<chart-1@orrery>" || pic.Header.Get("Content-Type") != "image/png" || !strings.HasPrefix(pic.Header.Get("Content-Disposition"), "inline") || !bytes.Equal(got, png) {
		t.Fatalf("picture %v: %q", pic.Header, got)
	}
	if _, err := parts.NextPart(); err != io.EOF {
		t.Fatalf("a part too many: %v", err)
	}
	plain := (&SMTP{from: "alerts@example.com"}).message("one@example.com", letter)
	if bytes.Contains(plain, []byte("multipart/related")) {
		t.Error("a letter with no pictures took a related part")
	}
}

func TestGraphSendsPicturesInline(t *testing.T) {
	var sent struct {
		Message struct {
			Attachments []map[string]any `json:"attachments"`
		} `json:"message"`
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/token") {
			_, _ = w.Write([]byte(`{"access_token":"graph-token","expires_in":3600}`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &sent)
		w.WriteHeader(202)
	}))
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "token")
	_ = os.WriteFile(file, []byte("workload-token\n"), 0o600)
	g, err := NewGraph(GraphConfig{AppID: "mail-app", TenantID: "tenant-1", TokenFile: file, From: "alerts@example.com", LoginURL: srv.URL, GraphURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	g.UseClient(srv.Client())
	if status, err := g.Send(context.Background(), "one@example.com", pictured); err != nil || status != 202 {
		t.Fatalf("send: %d %v", status, err)
	}
	if len(sent.Message.Attachments) != 1 {
		t.Fatalf("attachments %v", sent.Message.Attachments)
	}
	a := sent.Message.Attachments[0]
	if a["@odata.type"] != "#microsoft.graph.fileAttachment" || a["contentId"] != "chart-1@orrery" || a["isInline"] != true || a["contentType"] != "image/png" || a["name"] != "chart-1.png" {
		t.Errorf("attachment %v", a)
	}
	if raw, _ := a["contentBytes"].(string); raw == "" {
		t.Errorf("no bytes: %v", a)
	}
}
