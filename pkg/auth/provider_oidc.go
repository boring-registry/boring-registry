package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

const (
	// Requests share a single fetch of the signing keys.
	// Without a timeout, a hanging IdP response would block all requests.
	oidcRequestTimeout = 10 * time.Second

	// oidcFailedRefreshRetryInterval prevents that every request is delayed by a refresh attempt while the IdP is unavailable
	oidcFailedRefreshRetryInterval = time.Minute

	// Only one refresh should run at a time.
	// Otherwise, a slow refresh could finish last and overwrite newer keys with old ones, including revoked keys.
	// The minimum must be longer than oidcRequestTimeout, so that a refresh is always finished before the next one starts.
	oidcMinSigningKeyCacheTTL = time.Minute
)

type OidcProvider struct {
	logger             *slog.Logger
	issuer             string
	clientIdentifier   string
	audience           string
	provider           *oidc.Provider
	keysClient         *http.Client
	signingKeyCacheTTL time.Duration

	// mu guards the following fields
	mu sync.Mutex
	// The signing keys are cached by the verifier, which doesn't support expiring them.
	// They are refreshed by replacing the verifier.
	verifier  *oidc.IDTokenVerifier
	refreshAt time.Time
}

func (p *OidcProvider) String() string { return "oidc" }

// Verify verifies the token with the cached signing keys.
//
// If the signing keys can't be refreshed, the cached ones deliberately stay valid for as long as the IdP is unavailable.
// This allows clients to use their tokens during an outage, at the cost of trusting keys which were revoked in the meantime.
func (o *OidcProvider) Verify(ctx context.Context, token string) error {
	o.mu.Lock()
	verifier := o.verifier
	o.mu.Unlock()

	// Check method documentation to see what is verified and what not.
	// The returned IdToken can be used to verify claims.
	//
	// The token is verified with the cached keys first, so that malformed or forged tokens can neither trigger nor postpone a refresh.
	// Independent of this, go-oidc fetches the keys if a token is signed with an unknown key.
	if _, err := verifier.Verify(ctx, token); err != nil {
		return err
	}

	if !o.claimRefresh() {
		return nil
	}
	return o.refresh(ctx, token)
}

// refresh replaces the cached signing keys and verifies the token with the new ones.
//
// The discovery is deliberately not repeated, as an incomplete or failed discovery could otherwise break the verification with healthy keys.
// The boring-registry has to be restarted if the URL of the keys changes.
func (o *OidcProvider) refresh(ctx context.Context, token string) error {
	// A client could otherwise abort the refresh by disconnecting, and thereby extend the use of a revoked key.
	// The timeout of the HTTP client still applies.
	ctx = context.WithoutCancel(ctx)

	verifier := o.newVerifier()
	_, err := verifier.Verify(ctx, token)
	if isKeyFetchError(err) {
		o.logger.Warn("failed to refresh OIDC signing keys, continuing with cached keys", slog.String("err", err.Error()))
		return nil
	}

	o.mu.Lock()
	defer o.mu.Unlock()
	o.verifier = verifier
	o.refreshAt = time.Now().Add(o.signingKeyCacheTTL)

	return err
}

// claimRefresh returns whether the caller has to refresh the signing keys.
// Only a single caller is asked to refresh within oidcFailedRefreshRetryInterval, all others continue with the cached keys.
func (o *OidcProvider) claimRefresh() bool {
	o.mu.Lock()
	defer o.mu.Unlock()

	now := time.Now()
	if now.Before(o.refreshAt) {
		return false
	}

	o.refreshAt = now.Add(oidcFailedRefreshRetryInterval)
	return true
}

// newVerifier returns a verifier without any cached signing keys, they are fetched when the first token is verified
func (o *OidcProvider) newVerifier() *oidc.IDTokenVerifier {
	// The go-oidc library uses Config.ClientID to verify the "aud" claim in the JWT.
	// Some identity providers (e.g. Okta without API Access Management) issue tokens where "aud" doesn't match the OIDC client ID.
	// When an explicit audience is configured, we use it instead of the client ID for audience verification.
	expectedAudience := o.clientIdentifier
	if o.audience != "" {
		expectedAudience = o.audience
	}

	oidcConfig := &oidc.Config{
		ClientID: expectedAudience,
	}

	// The verifier outlives the request, therefore it must not use the context of the request
	return o.provider.VerifierContext(oidc.ClientContext(context.Background(), o.keysClient), oidcConfig)
}

// isKeyFetchError returns whether the verification failed because the signing keys couldn't be fetched.
// The go-oidc library doesn't provide a typed error, so we have to rely on the error message.
// If the message changes, tokens are rejected during an outage instead of being accepted by mistake.
func isKeyFetchError(err error) bool {
	return err != nil && strings.HasPrefix(err.Error(), "failed to verify signature: fetching keys")
}

func (o *OidcProvider) AuthURL() string {
	return o.provider.Endpoint().AuthURL
}

func (o *OidcProvider) TokenURL() string {
	return o.provider.Endpoint().TokenURL
}

func NewOidcProvider(ctx context.Context, issuer, clientIdentifier, audience string, signingKeyCacheTTL time.Duration) (*OidcProvider, error) {
	return newOidcProvider(ctx, http.DefaultTransport, issuer, clientIdentifier, audience, signingKeyCacheTTL)
}

func newOidcProvider(ctx context.Context, transport http.RoundTripper, issuer, clientIdentifier, audience string, signingKeyCacheTTL time.Duration) (*OidcProvider, error) {
	if signingKeyCacheTTL < oidcMinSigningKeyCacheTTL {
		return nil, fmt.Errorf("signing key cache TTL must be at least %s, but is %s", oidcMinSigningKeyCacheTTL, signingKeyCacheTTL)
	}

	logger := slog.Default()
	start := time.Now()
	client := &http.Client{Transport: transport, Timeout: oidcRequestTimeout}
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, client), issuer)
	if err != nil {
		return nil, err
	}

	logger.Info("finished initializing OIDC provider", slog.String("took", time.Since(start).String()))

	o := &OidcProvider{
		logger:             logger,
		issuer:             issuer,
		clientIdentifier:   clientIdentifier,
		audience:           audience,
		provider:           provider,
		keysClient:         &http.Client{Transport: &jwksRoundTripper{base: transport}, Timeout: oidcRequestTimeout},
		signingKeyCacheTTL: signingKeyCacheTTL,
		refreshAt:          time.Now().Add(signingKeyCacheTTL),
	}
	o.verifier = o.newVerifier()

	return o, nil
}

// jwksRoundTripper turns successful responses which don't contain a key set into errors, e.g. a JSON error or an HTML page.
// For example when an outage with the IdP leads to 200 status responses, but without keys.
//
// The go-oidc library would otherwise treat JSON without the "keys" member as an empty key set, and drop all cached signing keys.
// If "keys" is present but empty or null, the response is passed on, as the IdP explicitly doesn't trust any keys anymore.
type jwksRoundTripper struct {
	base http.RoundTripper
}

func (rt *jwksRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := rt.base.RoundTrip(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		return resp, err
	}

	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("failed to read key set: %w", err)
	}

	var keySet map[string]json.RawMessage
	if err := json.Unmarshal(body, &keySet); err != nil {
		return nil, fmt.Errorf("failed to decode key set: %w", err)
	}
	if _, ok := keySet["keys"]; !ok {
		return nil, errors.New("response is not a key set")
	}

	resp.Body = io.NopCloser(bytes.NewReader(body))
	return resp, nil
}
