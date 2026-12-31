package answers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/orchard-suite/platformkit/v3/events"
	"github.com/orchard-suite/platformkit/v3/telemetry"

	"github.com/orchard-suite/dispatch/internal/entra"
	"github.com/orchard-suite/dispatch/internal/notice"
)

// The events an answer is handed on as.
const (
	ReplyReceived = "dispatch.reply.received"
	MailReceived  = "dispatch.mail.received"
)

// Door is where one product takes answers: the URL that takes its events,
// and the scope dispatch signs in for to call it.
type Door struct {
	Producer string
	URL      string
	Scope    string
}

// ParseDoors reads the products that take answers: entries separated by
// commas, each "<producer>=<url>|<scope>".
func ParseDoors(list string) ([]Door, error) {
	var out []Door
	seen := map[string]bool{}
	for entry := range strings.SplitSeq(list, ",") {
		if entry = strings.TrimSpace(entry); entry == "" {
			continue
		}
		name, rest, _ := strings.Cut(entry, "=")
		at, scope, _ := strings.Cut(rest, "|")
		d := Door{Producer: strings.TrimSpace(name), URL: strings.TrimSpace(at), Scope: strings.TrimSpace(scope)}
		u, err := url.Parse(d.URL)
		switch {
		case d.Producer == "" || d.Scope == "":
			return nil, fmt.Errorf("%q is not <producer>=<url>|<scope>", entry)
		case err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "":
			return nil, fmt.Errorf("%s: %q is no absolute http or https URL", d.Producer, d.URL)
		case seen[d.Producer]:
			return nil, fmt.Errorf("%s is listed twice", d.Producer)
		}
		seen[d.Producer] = true
		out = append(out, d)
	}
	return out, nil
}

// App is the Entra app dispatch signs in to doors as, with the pod's
// federated workload token. LoginURL is Microsoft's public cloud when empty.
type App struct {
	ID        string
	TenantID  string
	TokenFile string
	LoginURL  string
}

// doors hands answers to products.
type doors struct {
	app    App
	client *http.Client
	by     map[string]door
}

type door struct {
	Door
	sign *entra.Signer
}

func newDoors(app App, list []Door) (*doors, error) {
	d := &doors{app: app, client: telemetry.Client(30 * time.Second), by: map[string]door{}}
	for _, one := range list {
		sign, err := entra.New(entra.Config{Name: "the answers app", AppID: app.ID, TenantID: app.TenantID, TokenFile: app.TokenFile, Scope: one.Scope, LoginURL: app.LoginURL})
		if err != nil {
			return nil, err
		}
		d.by[one.Producer] = door{Door: one, sign: sign}
	}
	return d, nil
}

// answered is an answer as an event says it. Token is the producer's own
// reply token; Notice names the event it came with. Files are read from
// dispatch's API at their path, with the producer's token.
type answered struct {
	Token  string     `json:"token,omitempty"`
	Notice *noticeRef `json:"notice,omitempty"`
	// Address is the registered address mail came to.
	Address string `json:"address,omitempty"`
	Subject string `json:"subject,omitempty"`
	// Thread is where mail stands in its conversation.
	Thread  *notice.Conversation `json:"thread,omitempty"`
	Medium  string               `json:"medium"`
	From    string               `json:"from"`
	Vouched bool                 `json:"vouched"`
	Text    string               `json:"text"`
	Files   []fileLink           `json:"files"`
}

type noticeRef struct {
	Kind string `json:"kind"`
	Key  string `json:"key"`
	// Person is who the notice was sent to, when it was sent to one person:
	// an answer may come from someone it was passed on to.
	Person string `json:"person,omitempty"`
}

type fileLink struct {
	notice.File
	Path string `json:"path"`
}

// event is the CloudEvent that hands an answer on. It says who dispatch
// heard, and gives them no authority: what an answer may do is the
// product's to decide.
func (d *doors) event(a notice.Answer, e notice.Event, token string) (events.Event, error) {
	data := answered{Medium: string(a.Medium), From: a.Sender, Vouched: a.Vouched, Text: a.Text, Files: []fileLink{}}
	typ, cause := MailReceived, a.ID
	if a.Kind == notice.ReplyAnswer {
		typ, cause = ReplyReceived, e.Key
		data.Token, data.Notice = token, &noticeRef{Kind: e.Kind, Key: e.Key, Person: a.Person}
	} else {
		data.Address, data.Subject, data.Thread = a.Address, a.Subject, a.Thread
	}
	for i, f := range a.Files {
		data.Files = append(data.Files, fileLink{File: f, Path: fmt.Sprintf("/v1/answers/%s/files/%d", a.ID, i)})
	}
	source := "app:" + d.app.ID
	return events.New(a.ID, source, typ, "", a.At, events.Suite{Actor: source, Authority: source, Cause: cause}, data)
}

// hand posts one event to a product's door, and answers its status, or 0
// when it did not answer.
func (d *doors) hand(ctx context.Context, to door, ev events.Event) (int, error) {
	token, err := to.sign.Token(ctx)
	if err != nil {
		return 0, err
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, to.URL, bytes.NewReader(raw))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", events.ContentType)
	res, err := d.client.Do(req)
	if err != nil {
		return 0, entra.Unwrap(err)
	}
	defer res.Body.Close()
	said, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return res.StatusCode, nil
	}
	if res.StatusCode == http.StatusUnauthorized {
		to.sign.Forget()
	}
	return res.StatusCode, errors.New(refusal(res.StatusCode, said))
}

// refusal is what a door said when it did not take an answer.
func refusal(status int, body []byte) string {
	var said struct {
		Error json.RawMessage `json:"error"`
	}
	_ = json.Unmarshal(body, &said)
	var words string
	if json.Unmarshal(said.Error, &words) != nil {
		var inner struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(said.Error, &inner)
		words = inner.Message
	}
	return strings.TrimSpace(fmt.Sprintf("the product answered %d: %s", status, entra.FirstLine(words)))
}

// refused says whether an answer means the product will never take this
// event. Being let in is a setting, so a 401, 403, or 404 is tried again.
func refused(status int) bool {
	switch status {
	case http.StatusBadRequest, http.StatusConflict, http.StatusGone, http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
		return true
	}
	return false
}
