package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/textproto"
	"net/url"
	"strings"
	"time"

	"github.com/orchard-suite/dispatch/internal/entra"
)

// graphCursor is how far Graph was read: the link that answers what came
// since, and when it was given. Graph forgets a link in time, and is then
// asked for the mail since the hour before.
type graphCursor struct {
	Link string    `json:"link"`
	At   time.Time `json:"at"`
}

// errGone is a link Graph no longer knows.
var errGone = errors.New("Graph no longer knows where the inbox was read to")

// Read asks Graph what came into the From mailbox's inbox. It needs the
// Mail.Read application role on that mailbox.
func (g *Graph) Read(ctx context.Context, cursor string, take func(Item) error) (string, error) {
	var at graphCursor
	if cursor != "" {
		if err := json.Unmarshal([]byte(cursor), &at); err != nil {
			return cursor, errors.New("the inbox's cursor is damaged")
		}
	}
	keep := func() string { raw, _ := json.Marshal(at); return string(raw) }
	users := strings.TrimRight(g.cfg.GraphURL, "/") + "/v1.0/users/" + url.PathEscape(g.cfg.From)
	since := func(t time.Time) string {
		return users + "/mailFolders/inbox/messages/delta?" + url.Values{"changeType": {"created"}, "$select": {"id"}, "$filter": {"receivedDateTime ge " + t.UTC().Format(time.RFC3339)}}.Encode()
	}
	now := time.Now()
	link := at.Link
	if link == "" {
		link = since(now)
	}
	for range 200 {
		var page struct {
			Value []struct {
				ID      string          `json:"id"`
				Removed json.RawMessage `json:"@removed"`
			} `json:"value"`
			Next  string `json:"@odata.nextLink"`
			Delta string `json:"@odata.deltaLink"`
		}
		raw, err := g.get(ctx, link, 8<<20)
		if errors.Is(err, errGone) && at.Link != "" {
			at.Link, link = "", since(at.At.Add(-time.Hour))
			continue
		}
		if err != nil {
			return keep(), err
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return keep(), errors.New("Graph's answer could not be read")
		}
		for _, v := range page.Value {
			if len(v.Removed) > 0 || v.ID == "" {
				continue
			}
			if err := g.offer(ctx, users+"/messages/"+url.PathEscape(v.ID), v.ID, take); err != nil {
				return keep(), err
			}
		}
		if page.Delta != "" {
			at = graphCursor{Link: page.Delta, At: now}
			return keep(), nil
		}
		if page.Next == "" {
			return keep(), errors.New("Graph's answer has no next link")
		}
		link = page.Next
		at.Link = link
		if at.At.IsZero() {
			at.At = now
		}
	}
	return keep(), nil
}

// offer reads one message's headers and hands it to take.
func (g *Graph) offer(ctx context.Context, at, id string, take func(Item) error) error {
	raw, err := g.get(ctx, at+"?$select=internetMessageHeaders", 4<<20)
	if errors.Is(err, errGone) {
		return nil // moved or deleted since it was listed
	}
	if err != nil {
		return err
	}
	var got struct {
		Headers []struct{ Name, Value string } `json:"internetMessageHeaders"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		return errors.New("Graph's message could not be read")
	}
	h := mail.Header{}
	for _, x := range got.Headers {
		name := textproto.CanonicalMIMEHeaderKey(x.Name)
		h[name] = append(h[name], x.Value)
	}
	return take(Item{ID: "graph:" + id, Header: h, Raw: func(ctx context.Context) ([]byte, error) { return g.get(ctx, at+"/$value", MaxMessage) }})
}

// get reads one address of Graph's, at most limit bytes.
func (g *Graph) get(ctx context.Context, at string, limit int64) ([]byte, error) {
	// A link Graph gave is followed only on Graph itself: the token goes with it.
	if !strings.HasPrefix(at, strings.TrimRight(g.cfg.GraphURL, "/")+"/") {
		return nil, errors.New("Graph gave a link to somewhere else")
	}
	token, err := g.sign.Token(ctx)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, at, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Prefer", `IdType="ImmutableId"`)
	res, err := g.client.Do(req)
	if err != nil {
		return nil, entra.Unwrap(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	switch {
	case res.StatusCode == http.StatusUnauthorized:
		g.sign.Forget()
	case res.StatusCode == http.StatusGone || res.StatusCode == http.StatusNotFound:
		return nil, errGone
	}
	if res.StatusCode != http.StatusOK {
		var said struct {
			Error struct{ Code, Message string } `json:"error"`
		}
		_ = json.NewDecoder(bytes.NewReader(raw)).Decode(&said)
		return nil, fmt.Errorf("Graph answered %d %s: %s", res.StatusCode, said.Error.Code, entra.FirstLine(said.Error.Message))
	}
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, ErrTooLarge
	}
	return raw, nil
}
