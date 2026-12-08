// Package azuremonitortest is a stand-in for Entra, for tests: each
// tenant's OpenID document and its own keys on one TLS server, and the
// tokens it signs for an action group's secure webhook.
package azuremonitortest

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/orchard-suite/dispatch/internal/azuremonitor"
)

const (
	// AppID is the desk's app the tokens are for; TenantID its home
	// tenant, and SecondTenantID another tenant it is consented into.
	// SecondAppID is a desk app registered in SecondTenantID alone.
	AppID          = "desk-app"
	SecondAppID    = "desk-app-2"
	TenantID       = "tenant-1"
	SecondTenantID = "tenant-2"
)

// Entra is the stand-in.
type Entra struct {
	*httptest.Server
	keys map[string]*rsa.PrivateKey
}

// New starts the stand-in, serving TenantID and SecondTenantID, each with
// its own key.
func New(t *testing.T) *Entra {
	t.Helper()
	e := &Entra{keys: map[string]*rsa.PrivateKey{}}
	for _, tenant := range []string{TenantID, SecondTenantID} {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		e.keys[tenant] = key
	}
	e.Server = httptest.NewTLSServer(http.HandlerFunc(e.serve))
	t.Cleanup(e.Close)
	return e
}

// Door is a door that lists only TenantID and reads this stand-in's keys.
func (e *Entra) Door(t *testing.T) *azuremonitor.Door {
	t.Helper()
	return e.DoorFor(t, TenantID)
}

// DoorFor is a door that lists tenants, each for AppID, and reads this
// stand-in's keys.
func (e *Entra) DoorFor(t *testing.T, tenants ...string) *azuremonitor.Door {
	t.Helper()
	apps := map[string]string{}
	for _, tenant := range tenants {
		apps[tenant] = AppID
	}
	return e.DoorWith(t, apps)
}

// DoorWith is a door that lists each tenant with its own app and reads
// this stand-in's keys.
func (e *Entra) DoorWith(t *testing.T, apps map[string]string) *azuremonitor.Door {
	t.Helper()
	d, err := azuremonitor.NewDoor(azuremonitor.DoorConfig{Apps: apps, LoginURL: e.URL, Client: e.Client()})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// Claims are a good token's claims: a v1 token Azure Monitor's app got for
// the desk's app, holding the role.
func (e *Entra) Claims() map[string]any {
	return e.ClaimsFor(TenantID)
}

// ClaimsFor are a good token's claims from an action group in tenant.
func (e *Entra) ClaimsFor(tenant string) map[string]any {
	return map[string]any{
		"iss": "https://sts.windows.net/" + tenant + "/", "tid": tenant, "aud": "api://" + AppID,
		"appid": azuremonitor.ActionGroupsAppID, "roles": []string{azuremonitor.Role},
		"exp": time.Now().Add(time.Hour).Unix(), "nbf": time.Now().Add(-time.Minute).Unix(),
	}
}

// Sign makes the Authorization header the action group sends, signed
// with TenantID's key.
func (e *Entra) Sign(claims map[string]any) string {
	return e.SignAs(TenantID, claims)
}

// SignAs makes the Authorization header signed with tenant's key.
func (e *Entra) SignAs(tenant string, claims map[string]any) string {
	head := enc(map[string]string{"alg": "RS256", "kid": "k1", "typ": "JWT"})
	body := enc(claims)
	digest := sha256.Sum256([]byte(head + "." + body))
	sig, _ := rsa.SignPKCS1v15(rand.Reader, e.keys[tenant], crypto.SHA256, digest[:])
	return "Bearer " + head + "." + body + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func enc(v any) string {
	raw, _ := json.Marshal(v)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func (e *Entra) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	tenant, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	key, ok := e.keys[tenant]
	switch {
	case !ok:
		http.NotFound(w, r)
	case rest == "v2.0/.well-known/openid-configuration":
		_ = json.NewEncoder(w).Encode(map[string]string{"jwks_uri": e.URL + "/" + tenant + "/keys"})
	case rest == "keys":
		n := base64.RawURLEncoding.EncodeToString(key.N.Bytes())
		x := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{"kty": "RSA", "kid": "k1", "n": n, "e": x}}})
	default:
		http.NotFound(w, r)
	}
}
