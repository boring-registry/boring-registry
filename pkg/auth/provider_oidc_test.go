package auth

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/boring-registry/boring-registry/pkg/auth/idptest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testIssuer             = "https://idp.example.com"
	testSigningKeyCacheTTL = 10 * time.Minute

	// errSignature is only returned if the keys could be fetched, in contrast to the more generic "failed to verify signature"
	errSignature = "failed to verify id token signature"
)

// oidcFixture is an OidcProvider connected to a fake IdP which publishes a single signing key
type oidcFixture struct {
	idp      *idptest.IdP
	key      idptest.SigningKey
	provider *OidcProvider
}

// testOidc runs the test in a synctest bubble, so that time.Sleep can be used to expire the cached keys without delaying the test
func testOidc(t *testing.T, test func(t *testing.T, f *oidcFixture)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		key := idptest.NewSigningKey(t, "first")
		idp := idptest.New(testIssuer, key)
		test(t, &oidcFixture{idp: idp, key: key, provider: newTestOidcProvider(t, idp, "")})
	})
}

func newTestOidcProvider(t *testing.T, idp *idptest.IdP, audience string) *OidcProvider {
	t.Helper()
	provider, err := newOidcProvider(t.Context(), idp, idp.Issuer(), idptest.ClientID, audience, testSigningKeyCacheTTL)
	require.NoError(t, err)
	return provider
}

func (f *oidcFixture) verify(ctx context.Context, token string) error {
	err := f.provider.Verify(ctx, token)
	// go-oidc returns before the fetched keys are cached, which would make subsequent assertions flaky
	synctest.Wait()
	return err
}

// assertError expects no error if want is empty
func assertError(t *testing.T, err error, want string) {
	t.Helper()
	if want == "" {
		assert.NoError(t, err)
	} else {
		assert.ErrorContains(t, err, want)
	}
}

func TestNewOidcProvider(t *testing.T) {
	const ttlErr = "signing key cache TTL must be at least 1m0s"

	tests := []struct {
		name           string
		ttl            time.Duration
		discoveryFault idptest.Fault
		wantErr        string
	}{
		{name: "default TTL", ttl: time.Hour},
		{name: "minimum TTL", ttl: time.Minute},
		{name: "TTL below minimum", ttl: time.Minute - time.Nanosecond, wantErr: ttlErr},
		{name: "zero TTL", ttl: 0, wantErr: ttlErr},
		{name: "negative TTL", ttl: -time.Second, wantErr: ttlErr},
		{name: "discovery unavailable", ttl: time.Hour, discoveryFault: idptest.Unavailable(), wantErr: "503"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			idp := idptest.NewServer(t)
			idp.SetFault(idptest.Discovery, tt.discoveryFault)

			provider, err := NewOidcProvider(t.Context(), idp.Issuer(), idptest.ClientID, "", tt.ttl)
			assertError(t, err, tt.wantErr)
			if err != nil {
				return
			}
			assert.Equal(t, idp.Issuer()+"/auth", provider.AuthURL())
			assert.Equal(t, idp.Issuer()+"/token", provider.TokenURL())
			assert.Equal(t, 0, idp.Requests(idptest.Keys), "keys should not be fetched on startup")
		})
	}
}

func TestNewOidcProvider_DiscoveryTimeout(t *testing.T) {
	testOidc(t, func(t *testing.T, f *oidcFixture) {
		f.idp.SetFault(idptest.Discovery, idptest.Hang())
		start := time.Now()
		_, err := newOidcProvider(t.Context(), f.idp, testIssuer, idptest.ClientID, "", testSigningKeyCacheTTL)
		assert.Error(t, err)
		assert.Equal(t, oidcRequestTimeout, time.Since(start))
	})
}

func TestOidcProvider_Verify(t *testing.T) {
	tests := []struct {
		name     string
		audience string
		claims   idptest.Claims
		// token overrides the token generated from the claims
		token   func(t *testing.T, f *oidcFixture) string
		wantErr string
	}{
		{name: "valid token"},
		{name: "audience override", audience: "example", claims: idptest.Claims{"aud": "example"}},
		{name: "wrong audience", claims: idptest.Claims{"aud": "example"}, wantErr: "expected audience"},
		{name: "missing audience", claims: idptest.Claims{"aud": nil}, wantErr: "expected audience"},
		{name: "wrong issuer", claims: idptest.Claims{"iss": "https://other.example.com"}, wantErr: "issued by a different provider"},
		{name: "expired token", claims: idptest.Claims{"exp": 0}, wantErr: "token is expired"},
		{
			name: "forged signature",
			token: func(t *testing.T, f *oidcFixture) string {
				return f.idp.Token(t, idptest.NewSigningKey(t, "first"), nil)
			},
			wantErr: errSignature,
		},
		{
			name:    "not a JWT",
			token:   func(*testing.T, *oidcFixture) string { return "static-token" },
			wantErr: "malformed jwt",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testOidc(t, func(t *testing.T, f *oidcFixture) {
				f.provider = newTestOidcProvider(t, f.idp, tt.audience)
				token := f.idp.Token(t, f.key, tt.claims)
				if tt.token != nil {
					token = tt.token(t, f)
				}

				assertError(t, f.verify(t.Context(), token), tt.wantErr)
			})
		})
	}
}

func TestOidcProvider_CachedKeys(t *testing.T) {
	replaceKey := func(t *testing.T, idp *idptest.IdP) {
		idp.SetKeys(idptest.NewSigningKey(t, "second"))
	}
	respondKeys := func(keys any) func(*testing.T, *idptest.IdP) {
		return func(_ *testing.T, idp *idptest.IdP) {
			idp.SetFault(idptest.Keys, idptest.Respond(map[string]any{"keys": keys}))
		}
	}

	tests := []struct {
		name string
		// change is applied to the IdP after the keys were cached
		change      func(t *testing.T, idp *idptest.IdP)
		wait        time.Duration
		wantErr     string
		wantFetches int
	}{
		{name: "before the TTL", wait: testSigningKeyCacheTTL - time.Second, wantFetches: 1},
		{name: "after the TTL", wait: testSigningKeyCacheTTL, wantFetches: 2},
		{name: "key revoked, before the TTL", change: replaceKey, wait: testSigningKeyCacheTTL - time.Second, wantFetches: 1},
		{name: "key revoked, after the TTL", change: replaceKey, wait: testSigningKeyCacheTTL, wantErr: errSignature, wantFetches: 2},
		{name: "empty key set, after the TTL", change: respondKeys([]any{}), wait: testSigningKeyCacheTTL, wantErr: errSignature, wantFetches: 2},
		{name: "null key set, after the TTL", change: respondKeys(nil), wait: testSigningKeyCacheTTL, wantErr: errSignature, wantFetches: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testOidc(t, func(t *testing.T, f *oidcFixture) {
				token := f.idp.Token(t, f.key, nil)
				require.NoError(t, f.verify(t.Context(), token))

				if tt.change != nil {
					tt.change(t, f.idp)
				}
				time.Sleep(tt.wait)
				assertError(t, f.verify(t.Context(), token), tt.wantErr)
				assert.Equal(t, tt.wantFetches, f.idp.Requests(idptest.Keys))

				// A revoked key must stay rejected after the refresh
				assertError(t, f.verify(t.Context(), token), tt.wantErr)
			})
		})
	}
}

func TestOidcProvider_CachesRefreshedKeys(t *testing.T) {
	testOidc(t, func(t *testing.T, f *oidcFixture) {
		token := f.idp.Token(t, f.key, nil)
		assert.NoError(t, f.verify(t.Context(), token))

		time.Sleep(testSigningKeyCacheTTL)
		for range 2 {
			assert.NoError(t, f.verify(t.Context(), token))
		}
		time.Sleep(testSigningKeyCacheTTL - time.Second)
		assert.NoError(t, f.verify(t.Context(), token))
		assert.Equal(t, 2, f.idp.Requests(idptest.Keys))
	})
}

func TestOidcProvider_SharesKeyFetch(t *testing.T) {
	testOidc(t, func(t *testing.T, f *oidcFixture) {
		token := f.idp.Token(t, f.key, nil)
		f.idp.SetFault(idptest.Keys, idptest.Delay(time.Second))

		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() { assert.NoError(t, f.provider.Verify(t.Context(), token)) })
		}
		wg.Wait()
		assert.Equal(t, 1, f.idp.Requests(idptest.Keys))
	})
}

func TestOidcProvider_RefreshBlocksSingleRequest(t *testing.T) {
	testOidc(t, func(t *testing.T, f *oidcFixture) {
		token := f.idp.Token(t, f.key, nil)
		assert.NoError(t, f.verify(t.Context(), token))

		f.idp.SetFault(idptest.Keys, idptest.Delay(time.Second))
		time.Sleep(testSigningKeyCacheTTL)

		var wg sync.WaitGroup
		var blocked atomic.Int32
		for i := range 20 {
			wg.Go(func() {
				// The requests are spread over the time before, during, and after the keys are replaced
				time.Sleep(time.Duration(i) * 100 * time.Millisecond)
				start := time.Now()
				assert.NoError(t, f.provider.Verify(t.Context(), token))
				if time.Since(start) > 0 {
					blocked.Add(1)
				}
			})
		}
		wg.Wait()
		assert.EqualValues(t, 1, blocked.Load())
		assert.Equal(t, 2, f.idp.Requests(idptest.Keys))
	})
}

func TestOidcProvider_KeyRotation(t *testing.T) {
	testOidc(t, func(t *testing.T, f *oidcFixture) {
		assert.NoError(t, f.verify(t.Context(), f.idp.Token(t, f.key, nil)))

		second := idptest.NewSigningKey(t, "second")
		f.idp.SetKeys(f.key, second)
		assert.NoError(t, f.verify(t.Context(), f.idp.Token(t, second, nil)))
		assert.NoError(t, f.verify(t.Context(), f.idp.Token(t, f.key, nil)))
		assert.Equal(t, 2, f.idp.Requests(idptest.Keys))
	})
}

func TestOidcProvider_ClientCannotAbortRefresh(t *testing.T) {
	testOidc(t, func(t *testing.T, f *oidcFixture) {
		token := f.idp.Token(t, f.key, nil)
		assert.NoError(t, f.verify(t.Context(), token))

		f.idp.SetKeys(idptest.NewSigningKey(t, "second"))
		f.idp.SetFault(idptest.Keys, idptest.Delay(2*time.Second))
		time.Sleep(testSigningKeyCacheTTL)

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		assert.ErrorContains(t, f.verify(ctx, token), errSignature)
		assert.ErrorContains(t, f.verify(t.Context(), token), errSignature)
	})
}

func TestOidcProvider_InvalidTokenDoesNotAffectRefresh(t *testing.T) {
	tests := []struct {
		name  string
		token func(t *testing.T, f *oidcFixture) string
	}{
		{
			name:  "not a JWT",
			token: func(*testing.T, *oidcFixture) string { return "static-token" },
		},
		{
			name: "forged signature",
			token: func(t *testing.T, f *oidcFixture) string {
				return f.idp.Token(t, idptest.NewSigningKey(t, "first"), nil)
			},
		},
		{
			name: "expired token",
			token: func(t *testing.T, f *oidcFixture) string {
				return f.idp.Token(t, f.key, idptest.Claims{"exp": 0})
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testOidc(t, func(t *testing.T, f *oidcFixture) {
				token := f.idp.Token(t, f.key, nil)
				assert.NoError(t, f.verify(t.Context(), token))

				// The cached keys can't be recovered during an outage if the invalid token replaces them
				f.idp.SetFault(idptest.Keys, idptest.Unavailable())
				time.Sleep(testSigningKeyCacheTTL)
				assert.Error(t, f.verify(t.Context(), tt.token(t, f)))

				before := f.idp.Requests(idptest.Keys)
				assert.NoError(t, f.verify(t.Context(), token))
				assert.Equal(t, before+1, f.idp.Requests(idptest.Keys), "the refresh should still be due")
			})
		})
	}
}

func TestOidcProvider_Outage(t *testing.T) {
	tests := []struct {
		name  string
		fault idptest.Fault
	}{
		{name: "unavailable", fault: idptest.Unavailable()},
		{name: "hang", fault: idptest.Hang()},
		{name: "aborted", fault: idptest.Abort()},
		{name: "HTML", fault: idptest.RespondHTML()},
		{name: "JSON error", fault: idptest.Respond(map[string]any{"error": "unavailable"})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testOidc(t, func(t *testing.T, f *oidcFixture) {
				token := f.idp.Token(t, f.key, nil)
				assert.NoError(t, f.verify(t.Context(), token))

				f.idp.SetFault(idptest.Keys, tt.fault)
				time.Sleep(testSigningKeyCacheTTL)
				start := time.Now()
				for range 5 {
					assert.NoError(t, f.verify(t.Context(), token))
				}
				assert.LessOrEqual(t, time.Since(start), oidcRequestTimeout)
				assert.Equal(t, 2, f.idp.Requests(idptest.Keys), "the refresh should not be attempted for every request")

				// The key is revoked during the outage, which has to be noticed with the next attempt after the recovery
				f.idp.SetKeys(idptest.NewSigningKey(t, "second"))
				f.idp.SetFault(idptest.Keys, nil)
				time.Sleep(oidcFailedRefreshRetryInterval)
				assert.ErrorContains(t, f.verify(t.Context(), token), errSignature)
			})
		})
	}
}

func TestOidcProvider_UnknownKeyDuringOutage(t *testing.T) {
	testOidc(t, func(t *testing.T, f *oidcFixture) {
		token := f.idp.Token(t, f.key, nil)
		assert.NoError(t, f.verify(t.Context(), token))

		// go-oidc fetches the keys for the unknown key and must not replace the cached ones with the invalid response
		f.idp.SetFault(idptest.Keys, idptest.Respond(map[string]any{"error": "unavailable"}))
		assert.Error(t, f.verify(t.Context(), f.idp.Token(t, idptest.NewSigningKey(t, "unknown"), nil)))
		assert.Equal(t, 2, f.idp.Requests(idptest.Keys))
		assert.NoError(t, f.verify(t.Context(), token))
	})
}

func TestOidcProvider_OutageWithoutCachedKeys(t *testing.T) {
	testOidc(t, func(t *testing.T, f *oidcFixture) {
		token := f.idp.Token(t, f.key, nil)
		f.idp.SetFault(idptest.Keys, idptest.Unavailable())
		err := f.verify(t.Context(), token)
		assert.True(t, isKeyFetchError(err), "unexpected error: %v", err)

		f.idp.SetFault(idptest.Keys, nil)
		assert.NoError(t, f.verify(t.Context(), token))
	})
}
