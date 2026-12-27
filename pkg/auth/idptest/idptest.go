// Package idptest provides a fake OIDC identity provider (IdP) for tests.
//
// It can be used with a real server through NewServer, or as http.RoundTripper without any network.
// The latter is required within a testing/synctest bubble, where goroutines blocked on network I/O prevent the time from advancing.
package idptest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/coreos/go-oidc/v3/oidc/oidctest"
)

// ClientID is the default audience of tokens
const ClientID = "boring-registry"

const (
	discoveryPath = "/.well-known/openid-configuration"
	keysPath      = "/keys"
)

// Endpoint identifies an endpoint of the IdP independent of its path
type Endpoint int

const (
	Discovery Endpoint = iota
	Keys
)

type SigningKey struct {
	id  string
	alg string
	key crypto.Signer
}

// NewSigningKey returns an ES256 key
func NewSigningKey(t testing.TB, id string) SigningKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("failed to generate signing key: %v", err)
	}
	return SigningKey{id: id, alg: oidc.ES256, key: key}
}

// Claims are merged into the default claims of a token, a nil value removes the default claim
type Claims map[string]any

type IdP struct {
	issuer string

	mu       sync.Mutex
	keys     []SigningKey
	faults   map[Endpoint]Fault
	requests map[Endpoint]int
}

// New returns an IdP for an issuer URL without a trailing slash
func New(issuer string, keys ...SigningKey) *IdP {
	return &IdP{
		issuer:   issuer,
		keys:     keys,
		faults:   make(map[Endpoint]Fault),
		requests: make(map[Endpoint]int),
	}
}

// NewServer returns an IdP which is reachable over the network at its issuer URL
func NewServer(t testing.TB, keys ...SigningKey) *IdP {
	t.Helper()
	idp := New("", keys...)
	s := httptest.NewUnstartedServer(idp)
	idp.issuer = "http://" + s.Listener.Addr().String()
	s.Start()
	t.Cleanup(s.Close)
	return idp
}

func (i *IdP) Issuer() string { return i.issuer }

// SetKeys replaces the published signing keys
func (i *IdP) SetKeys(keys ...SigningKey) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.keys = keys
}

// SetFault changes the behavior of an endpoint until it's called with a nil fault
func (i *IdP) SetFault(e Endpoint, f Fault) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.faults[e] = f
}

// Requests returns how many requests an endpoint has received
func (i *IdP) Requests(e Endpoint) int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.requests[e]
}

// Token returns a signed token, which is valid for one hour unless the claims are overridden
func (i *IdP) Token(t testing.TB, key SigningKey, overrides Claims) string {
	t.Helper()
	now := time.Now()
	claims := Claims{
		"iss": i.issuer,
		"aud": ClientID,
		"sub": "example",
		"iat": now.Unix(),
		"exp": now.Add(time.Hour).Unix(),
	}
	maps.Copy(claims, overrides)
	maps.DeleteFunc(claims, func(_ string, v any) bool { return v == nil })

	raw, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("failed to marshal claims: %v", err)
	}
	return oidctest.SignIDToken(key.key, key.id, key.alg, string(raw))
}

func (i *IdP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	endpoint, ok := i.endpoint(r)
	if !ok {
		http.NotFound(w, r)
		return
	}

	// The keys are captured when the request arrives, SetKeys doesn't affect responses which are already delayed by a fault
	i.mu.Lock()
	i.requests[endpoint]++
	keys, fault := i.keys, i.faults[endpoint]
	i.mu.Unlock()

	var handler http.Handler
	switch endpoint {
	case Discovery:
		handler = i.discoveryHandler()
	case Keys:
		handler = keysHandler(keys)
	}
	if fault != nil {
		handler = fault(handler)
	}
	handler.ServeHTTP(w, r)
}

// RoundTrip serves the request in memory
func (i *IdP) RoundTrip(r *http.Request) (*http.Response, error) {
	if origin := r.URL.Scheme + "://" + r.URL.Host; origin != i.issuer && !strings.HasPrefix(i.issuer, origin+"/") {
		return nil, fmt.Errorf("request to %s doesn't match the issuer %s", r.URL, i.issuer)
	}

	rec := httptest.NewRecorder()
	aborted := i.serve(rec, r)
	if err := r.Context().Err(); err != nil {
		return nil, err
	}

	resp := rec.Result()
	if aborted {
		resp.Body = io.NopCloser(io.MultiReader(resp.Body, iotest.ErrReader(io.ErrUnexpectedEOF)))
	}
	return resp, nil
}

// serve returns whether the handler has aborted the response, equivalent to how http.Server treats http.ErrAbortHandler
func (i *IdP) serve(w http.ResponseWriter, r *http.Request) (aborted bool) {
	defer func() {
		if v := recover(); v == http.ErrAbortHandler {
			aborted = true
		} else if v != nil {
			panic(v)
		}
	}()
	i.ServeHTTP(w, r)
	return false
}

func (i *IdP) endpoint(r *http.Request) (Endpoint, bool) {
	issuer, err := url.Parse(i.issuer)
	if err != nil {
		return 0, false
	}
	switch r.URL.Path {
	case issuer.Path + discoveryPath:
		return Discovery, true
	case issuer.Path + keysPath:
		return Keys, true
	default:
		return 0, false
	}
}

func (i *IdP) discoveryHandler() http.Handler {
	return Respond(map[string]any{
		"issuer":                                i.issuer,
		"authorization_endpoint":                i.issuer + "/auth",
		"token_endpoint":                        i.issuer + "/token",
		"jwks_uri":                              i.issuer + keysPath,
		"id_token_signing_alg_values_supported": []string{oidc.ES256},
	})(nil)
}

func keysHandler(keys []SigningKey) http.Handler {
	server := &oidctest.Server{}
	for _, k := range keys {
		server.PublicKeys = append(server.PublicKeys, oidctest.PublicKey{PublicKey: k.key.Public(), KeyID: k.id, Algorithm: k.alg})
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// oidctest only serves the keys at a fixed path
		r = r.Clone(r.Context())
		r.URL.Path = "/keys"
		server.ServeHTTP(w, r)
	})
}
