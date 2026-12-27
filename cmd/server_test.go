package cmd

import (
	"context"
	"testing"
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
