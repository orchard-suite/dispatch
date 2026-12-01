// Package vantage opens an action item as an item of a program's work kind
// in a Vantage hub, and reads whether items are done. Where a program files
// its work is the hub's scope tree, read each time; the desk keeps no copy.
package vantage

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

	"github.com/orchard-suite/platformkit/v3/telemetry"
	"gopkg.in/yaml.v3"

	"github.com/orchard-suite/dispatch/internal/entra"
)

// Client holds an automation token that authors in the workspaces where
// programs file work. The token is a secret and never appears in an error.
type Client struct {
	base   string
	token  string
	client *http.Client
}

// New makes a client for the hub at base, or nil when either is empty.
func New(base, token string) *Client {
	base, token = strings.TrimRight(strings.TrimSpace(base), "/"), strings.TrimSpace(token)
	if base == "" || token == "" {
		return nil
	}
	return &Client{base: base, token: token, client: telemetry.Client(20 * time.Second)}
}

// UseHTTP swaps the HTTP client, for a test's own server.
func (c *Client) UseHTTP(h *http.Client) { c.client = h }

// Place is where a program files work: a workspace and the prefix of its
// work kind.
type Place struct {
	Program   string
	Workspace string
	Kind      string
}

// NoWorkError says a program has no workspace that names a work kind, so
// an item has nowhere to open.
type NoWorkError struct{ Program string }

func (e NoWorkError) Error() string {
	return e.Program + " has no workspace that names a work kind in the hub's scope tree"
}

// Item is an item the hub opened.
type Item struct {
	Key string
	URL string
}

// APIError is the hub's refusal, with its own words.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("Vantage answered %d: %s", e.Status, e.Message)
}

// call sends one request. A write names key, which the hub keeps so the
// same write sent twice lands once.
func (c *Client) call(ctx context.Context, method, path, key string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/api/v1"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	res, err := c.client.Do(req)
	if err != nil {
		return entra.Unwrap(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		return &APIError{Status: res.StatusCode, Message: entra.FirstLine(e.Error)}
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// scope is the front matter of a scope's text: the workspaces that name it
// as their owner, those that serve it as their program, and each one's
// work kind.
type scope struct {
	Workspaces []string          `yaml:"workspaces"`
	ServedBy   []string          `yaml:"served_by"`
	Work       map[string]string `yaml:"work"`
}

// Place reads where a program, a scope id such as program:shop, files
// work: its first own workspace that names a work kind, else the first
// that serves it and names one. One with none answers NoWorkError.
func (c *Client) Place(ctx context.Context, program string) (Place, error) {
	var got struct {
		Text string `json:"text"`
	}
	if err := c.call(ctx, http.MethodGet, "/text/read?address="+url.QueryEscape("scopes/"+program), "", nil, &got); err != nil {
		return Place{}, err
	}
	front, ok := frontMatter(got.Text)
	if !ok {
		return Place{}, fmt.Errorf("the hub's text for %s has no front matter", program)
	}
	var s scope
	if err := yaml.Unmarshal([]byte(front), &s); err != nil {
		return Place{}, fmt.Errorf("the hub's text for %s: %w", program, err)
	}
	for _, ws := range append(s.Workspaces, s.ServedBy...) {
		if kind := s.Work[ws]; kind != "" {
			return Place{Program: program, Workspace: ws, Kind: kind}, nil
		}
	}
	return Place{}, NoWorkError{Program: program}
}

func frontMatter(text string) (string, bool) {
	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return "", false
	}
	front, _, ok := strings.Cut(rest, "\n---\n")
	return front, ok
}

// Open makes an item of the place's kind serving its program, by the
// desk's own key ref, so a second call answers the same item.
func (c *Client) Open(ctx context.Context, p Place, ref, title, body string) (Item, error) {
	var got struct {
		Key string `json:"key"`
	}
	in := map[string]any{"kind": p.Kind, "ref": ref, "title": title, "body": body, "scope": p.Program}
	if err := c.call(ctx, http.MethodPut, "/items", ref, in, &got); err != nil {
		return Item{}, err
	}
	if got.Key == "" {
		return Item{}, errors.New("Vantage answered no item key")
	}
	return Item{Key: got.Key, URL: c.base + "/w/" + url.PathEscape(p.Workspace) + "/work/" + url.PathEscape(got.Key)}, nil
}

// readBatch is how many keys one read names.
const readBatch = 50

// Done says, for each key the hub answers, whether its item is done. A
// key the hub does not answer is left out.
func (c *Client) Done(ctx context.Context, keys []string) (map[string]bool, error) {
	out := map[string]bool{}
	for start := 0; start < len(keys); start += readBatch {
		batch := keys[start:min(start+readBatch, len(keys))]
		var got struct {
			Items []struct {
				Card *struct {
					Key   string `json:"key"`
					Class string `json:"class"`
				} `json:"card"`
			} `json:"items"`
		}
		q := url.Values{"keys": {strings.Join(batch, ",")}, "fields": {"key,class"}}
		if err := c.call(ctx, http.MethodGet, "/items?"+q.Encode(), "", nil, &got); err != nil {
			return out, err
		}
		for _, it := range got.Items {
			if it.Card != nil {
				out[it.Card.Key] = it.Card.Class == "done"
			}
		}
	}
	return out, nil
}
