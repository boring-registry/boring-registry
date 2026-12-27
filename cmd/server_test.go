package cmd

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/boring-registry/boring-registry/pkg/auth/idptest"

	"github.com/stretchr/testify/assert"
)

func TestAuthMiddleware(t *testing.T) {
	idp := idptest.NewServer(t)

	tests := []struct {
		name             string
		authOidcIssuer   string
		authOidcClientId string
		authOktaIssuer   string
		authOktaClientId string
		authOktaAuthz    string
		authOktaToken    string
		wantErr          bool
		errMessage       string
	}{
		{
			name:             "only OIDC is configured",
			authOidcIssuer:   idp.Issuer(),
			authOidcClientId: "boring-registry",
		},
		{
			name:             "OIDC and Okta are both configured",
			authOidcIssuer:   idp.Issuer(),
			authOidcClientId: "boring-registry",
			authOktaIssuer:   "something",
			wantErr:          true,
			errMessage:       "both OIDC and Okta are configured, only one is allowed at a time",
		},
		{
			name:             "Okta is configured",
			authOktaIssuer:   "something",
			authOktaClientId: "boring-registry",
			authOktaAuthz:    "/authz",
			authOktaToken:    "/token",
		},
	}

	for _, test := range tests {
		// Initializing global variables, this is potentially problematic!
		flagAuthOidcIssuer = test.authOidcIssuer
		flagAuthOidcClientId = test.authOidcClientId
		flagAuthOidcSigningKeyCacheTTL = time.Hour
		flagAuthOktaIssuer = test.authOktaIssuer
		flagAuthOktaClientId = test.authOktaClientId
		flagAuthOktaAuthz = test.authOktaAuthz
		flagAuthOktaToken = test.authOktaToken

		mw, login, err := authMiddleware(context.Background())
		if test.wantErr {
			assert.Error(t, err)
			assert.ErrorContains(t, err, test.errMessage)
		} else {
			assert.NoError(t, err)
			if assert.NotNil(t, login) {
				if test.authOidcIssuer != "" {
					assert.Equal(t, test.authOidcClientId, login.Client)
				} else if test.authOktaIssuer != "" {
					assert.Equal(t, test.authOktaClientId, login.Client)
				}
				assert.NotEmpty(t, login.Authz)
				assert.NotEmpty(t, login.Token)
				assert.NotEmpty(t, login.GrantTypes)
				assert.NotEmpty(t, login.Ports)
			}
			assert.NotNil(t, mw)
		}
	}
}

func TestShutdownServers(t *testing.T) {
	tests := []struct {
		name            string
		requestDuration time.Duration
		wantElapsed     time.Duration
	}{
		{
			name:            "waits for in-flight requests",
			requestDuration: 10 * time.Second,
			wantElapsed:     10 * time.Second,
		},
		{
			name:            "stops waiting after the timeout",
			requestDuration: shutdownTimeout + 10*time.Second,
			wantElapsed:     shutdownTimeout,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// All durations are based on the fake clock of synctest, the test doesn't wait in real time
			synctest.Test(t, func(t *testing.T) {
				server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					time.Sleep(test.requestDuration)
				}))
				telemetryServer := httptest.NewTestServer(t, http.NotFoundHandler())

				// The in-memory servers are only started once their client is requested
				client, telemetryClient := server.Client(), telemetryServer.Client()

				requestErr := make(chan error, 1)
				go func() {
					resp, err := client.Get(server.URL)
					if err == nil {
						err = resp.Body.Close()
					}
					requestErr <- err
				}()
				synctest.Wait() // Returns once the request handler is sleeping

				// The context is already canceled when the shutdown is triggered by a signal
				ctx, cancel := context.WithCancel(t.Context())
				cancel()

				begin := time.Now()
				shutdownServers(ctx, shutdownTimeout, server.Config, telemetryServer.Config)

				// http.Server.Shutdown polls for completed requests at least every 500ms, plus jitter
				assert.InDelta(t, test.wantElapsed.Seconds(), time.Since(begin).Seconds(), 1)

				// Shutdown doesn't interrupt requests that exceed the timeout, they're only cut off once the process exits
				assert.NoError(t, <-requestErr)

				// All servers have to be shut down, even if the timeout was already exceeded by a previous one
				for _, c := range []*http.Client{client, telemetryClient} {
					// The in-memory network leaves connections to a stopped server pending instead of refusing them.
					// The timeout has to exceed the requestDuration, as requests to a running server would otherwise fail as well.
					c.Timeout = test.requestDuration + time.Minute
					resp, err := c.Get("http://example.com")
					if !assert.Error(t, err, "server still accepts connections") {
						_ = resp.Body.Close()
					}
				}
			})
		})
	}
}
