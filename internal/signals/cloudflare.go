package signals

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/orchard-suite/platformkit/v3/telemetry"
)

// CloudflareQuery is one line of a cloudflare store:
//
//	<dataset> [seen] [where <filter>]
//
// dataset is one of the store's adaptive groups in Cloudflare's GraphQL
// Analytics API: a zone's, such as httpRequestsAdaptiveGroups or
// dnsAnalyticsAdaptiveGroups, or an account's, such as
// accessLoginRequestsAdaptiveGroups. The read answers how many events of
// it fell in the window and match where, which is the dataset's own filter
// fields in GraphQL's input syntax, to the end of the line, such as
// edgeResponseStatus_geq: 500. Cloudflare answers no group for a filter
// that matched nothing, so seen answers 0 then when the dataset holds any
// event in the window, and no data when it holds none: a window with no
// traffic shows no harm it could have.
type CloudflareQuery struct {
	Dataset string
	Seen    bool
	Filter  string
}

// datasetRe is an adaptive groups dataset's name in the GraphQL schema.
var datasetRe = regexp.MustCompile(`^[a-z][A-Za-z0-9]*Groups$`)

// ParseCloudflare reads a cloudflare query, before or after its
// parameters are filled.
func ParseCloudflare(text string) (CloudflareQuery, error) {
	head, filter, hasFilter := text, "", false
	if at := whereRe.FindStringIndex(text); at != nil {
		head, filter, hasFilter = text[:at[0]], text[at[1]:], true
	}
	words := strings.Fields(head)
	if len(words) == 0 || len(words) > 2 {
		return CloudflareQuery{}, errors.New("a cloudflare query is `<dataset> [seen] [where <filter>]`")
	}
	q := CloudflareQuery{Dataset: words[0]}
	if !datasetRe.MatchString(q.Dataset) {
		return CloudflareQuery{}, fmt.Errorf("%q is not a dataset, such as httpRequestsAdaptiveGroups", q.Dataset)
	}
	if len(words) == 2 {
		if words[1] != "seen" {
			return CloudflareQuery{}, fmt.Errorf("%q is not seen or where", words[1])
		}
		q.Seen = true
	}
	if hasFilter {
		q.Filter = strings.TrimSpace(filter)
		if q.Filter == "" {
			return CloudflareQuery{}, errors.New("where needs a filter")
		}
		if strings.ContainsAny(paramRe.ReplaceAllString(q.Filter, ""), "{}()") {
			return CloudflareQuery{}, errors.New("where is a list of the dataset's filter fields, such as edgeResponseStatus_geq: 500, with no braces")
		}
	}
	return q, nil
}

// graphqlString quotes a value for a GraphQL string in double quotes, as
// in clientRequestHTTPHost: "{x}".
func graphqlString(v string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(v)
}

// Cloudflare reads one zone's or one account's analytics from
// Cloudflare's GraphQL Analytics API with an API token. The token needs
// only Analytics Read on what it reads: the zone's, or the account's.
type Cloudflare struct {
	// node and tag are where the datasets hang in the schema: zones by
	// zoneTag, or accounts by accountTag.
	node, tag string
	id        string
	token     string
	base      string
	client    *http.Client
}

// NewCloudflare reads a store's zone, or its account when it names no
// zone, with the token.
func NewCloudflare(st Store, token string) *Cloudflare {
	c := &Cloudflare{node: "zones", tag: "zoneTag", id: st.Zone, token: token, base: "https://api.cloudflare.com/client/v4/graphql", client: telemetry.Client(30 * time.Second)}
	if st.Zone == "" {
		c.node, c.tag, c.id = "accounts", "accountTag", st.Account
	}
	return c
}

// UseBase points the adapter at another server, for a test.
func (c *Cloudflare) UseBase(base string) { c.base = base }

// Read answers the query's count over the window.
func (c *Cloudflare) Read(ctx context.Context, q Query) (float64, error) {
	text, err := Render(q, graphqlString)
	if err != nil {
		return 0, err
	}
	cq, err := ParseCloudflare(text)
	if err != nil {
		return 0, err
	}
	n, err := c.count(ctx, cq.Dataset, cq.Filter, q.From, q.To)
	if errors.Is(err, ErrNoData) && cq.Seen && cq.Filter != "" {
		if all, seen := c.count(ctx, cq.Dataset, "", q.From, q.To); seen == nil && all > 0 {
			return 0, nil
		}
	}
	return n, err
}

// count asks for the dataset's events in [from, to) that match filter,
// as one group with no dimensions.
func (c *Cloudflare) count(ctx context.Context, dataset, filter string, from, to time.Time) (float64, error) {
	where := "datetime_geq: $from, datetime_lt: $to"
	if filter != "" {
		where += ", " + filter
	}
	body, err := json.Marshal(map[string]any{
		"query": "query($id: String!, $from: Time!, $to: Time!) { viewer { scope: " + c.node + "(filter: {" + c.tag + ": $id}) { groups: " +
			dataset + "(limit: 1, filter: {" + where + "}) { count } } } }",
		"variables": map[string]string{"id": c.id, "from": from.UTC().Format(time.RFC3339), "to": to.UTC().Format(time.RFC3339)},
	})
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("cloudflare: %w", err)
	}
	defer res.Body.Close()
	var answer struct {
		Data *struct {
			Viewer struct {
				Scope []struct {
					Groups []struct {
						Count float64 `json:"count"`
					} `json:"groups"`
				} `json:"scope"`
			} `json:"viewer"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&answer); err != nil {
		return 0, fmt.Errorf("cloudflare answered %d with no JSON", res.StatusCode)
	}
	if len(answer.Errors) > 0 {
		return 0, fmt.Errorf("cloudflare answered %d: %s", res.StatusCode, answer.Errors[0].Message)
	}
	if res.StatusCode != http.StatusOK || answer.Data == nil {
		return 0, fmt.Errorf("cloudflare answered %d", res.StatusCode)
	}
	if len(answer.Data.Viewer.Scope) == 0 {
		return 0, fmt.Errorf("cloudflare holds no %s %s the token may read", strings.TrimSuffix(c.node, "s"), c.id)
	}
	total, found := 0.0, false
	for _, g := range answer.Data.Viewer.Scope[0].Groups {
		total, found = total+g.Count, true
	}
	if !found {
		return 0, ErrNoData
	}
	return number(total)
}
