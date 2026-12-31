// Package answerstest is a stand-in for a product that takes answers and for
// the Entra tenant dispatch signs in to its door with, for tests.
package answerstest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/orchard-suite/dispatch/internal/answers"
	"github.com/orchard-suite/dispatch/internal/notice"
)

// Scope is what the product's door is signed in for.
const Scope = "api://beacon/.default"

// Answer is what a product reads in an event.
type Answer struct {
	Type, Source, ID string
	Data             struct {
		Token  string
		Notice *struct{ Kind, Key, Person string }
		Address, Subject, Medium,
		From, Text string
		Vouched bool
		Thread  *notice.Conversation
		Files   []struct {
			Name, Type, SHA256, Path string
			Size                     int
			Quoted                   bool
		}
	}
}

// Product takes answers, or refuses them with Status.
type Product struct {
	t      *testing.T
	srv    *httptest.Server
	App    answers.App
	mu     sync.Mutex
	status int
	got    []Answer
	tries  int
}

// New starts the stand-in.
func New(t *testing.T) *Product {
	t.Helper()
	p := &Product{t: t, status: http.StatusAccepted}
	p.srv = httptest.NewServer(p)
	t.Cleanup(p.srv.Close)
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("workload-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.App = answers.App{ID: "dispatch-app", TenantID: "tenant-1", TokenFile: file, LoginURL: p.srv.URL}
	return p
}

// Door is where the product takes answers.
func (p *Product) Door(producer string) answers.Door {
	return answers.Door{Producer: producer, URL: p.srv.URL + "/api/v1/events", Scope: Scope}
}

// Answers sets the status the product answers with from now on.
func (p *Product) Answers(status int) {
	p.mu.Lock()
	p.status = status
	p.mu.Unlock()
}

// Got is every answer the product took, and how often it was asked to.
func (p *Product) Got() ([]Answer, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Answer{}, p.got...), p.tries
}

func (p *Product) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/token") {
		if r.FormValue("scope") != Scope || r.FormValue("client_assertion") != "workload-token" || r.FormValue("client_secret") != "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"door-token","expires_in":3600}`)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.tries++
	if r.URL.Path != "/api/v1/events" || r.Header.Get("Authorization") != "Bearer door-token" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/cloudevents+json") {
		p.t.Errorf("the door was called wrong: %s %v", r.URL.Path, r.Header)
	}
	if p.status >= 300 {
		w.WriteHeader(p.status)
		_, _ = io.WriteString(w, `{"error":"not today"}`)
		return
	}
	var a Answer
	if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
		p.t.Error(err)
	}
	p.got = append(p.got, a)
	w.WriteHeader(p.status)
}
