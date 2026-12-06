package storage

import (
	"testing"

	"github.com/boring-registry/boring-registry/pkg/core"

	assertion "github.com/stretchr/testify/assert"
)

func TestUnmarshalSigningKeys(t *testing.T) {
	t.Parallel()

	key := core.GPGPublicKey{
		KeyID:      "51852D87348FFC4C",
		ASCIIArmor: "-----BEGIN PGP PUBLIC KEY BLOCK-----",
	}

	testCases := []struct {
		name        string
		body        string
		allowEmpty  bool
		expected    []core.GPGPublicKey
		expectError bool
	}{
		{
			name:        "invalid json",
			body:        `not json`,
			expectError: true,
		},
		{
			name:        "invalid json with allowEmpty",
			body:        `not json`,
			allowEmpty:  true,
			expectError: true,
		},
		{
			name:        "empty gpg_public_keys",
			body:        `{"gpg_public_keys":[]}`,
			expectError: true,
		},
		{
			name:       "empty gpg_public_keys with allowEmpty",
			body:       `{"gpg_public_keys":[]}`,
			allowEmpty: true,
			expected:   []core.GPGPublicKey{},
		},
		{
			name:        "core.SigningKeys format with an incomplete key",
			body:        `{"gpg_public_keys":[{"key_id":""}]}`,
			expectError: true,
		},
		{
			name:        "empty object",
			body:        `{}`,
			expectError: true,
		},
		{
			// The mirror copier stores {} for upstream providers without signing keys and has to read it back
			name:       "empty object with allowEmpty",
			body:       `{}`,
			allowEmpty: true,
			expected:   []core.GPGPublicKey{},
		},
		{
			name:     "core.SigningKeys format",
			body:     `{"gpg_public_keys":[{"key_id":"51852D87348FFC4C","ascii_armor":"-----BEGIN PGP PUBLIC KEY BLOCK-----"}]}`,
			expected: []core.GPGPublicKey{key},
		},
		{
			name:     "legacy core.GPGPublicKey format",
			body:     `{"key_id":"51852D87348FFC4C","ascii_armor":"-----BEGIN PGP PUBLIC KEY BLOCK-----"}`,
			expected: []core.GPGPublicKey{key},
		},
		{
			name:       "legacy core.GPGPublicKey format with allowEmpty",
			body:       `{"key_id":"51852D87348FFC4C","ascii_armor":"-----BEGIN PGP PUBLIC KEY BLOCK-----"}`,
			allowEmpty: true,
			expected:   []core.GPGPublicKey{key},
		},
		{
			name:        "legacy core.GPGPublicKey format without ascii_armor",
			body:        `{"key_id":"51852D87348FFC4C"}`,
			expectError: true,
		},
		{
			name:        "legacy core.GPGPublicKey format without key_id",
			body:        `{"ascii_armor":"-----BEGIN PGP PUBLIC KEY BLOCK-----"}`,
			expectError: true,
		},
		{
			name:       "legacy core.GPGPublicKey format without key_id with allowEmpty",
			body:       `{"ascii_armor":"-----BEGIN PGP PUBLIC KEY BLOCK-----"}`,
			allowEmpty: true,
			expected:   []core.GPGPublicKey{},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			assert := assertion.New(t)

			signingKeys, err := unmarshalSigningKeys([]byte(tc.body), tc.allowEmpty)
			if tc.expectError {
				assert.Error(err)
				return
			}

			assert.NoError(err)
			if !assert.NotNil(signingKeys) {
				return
			}
			assert.Equal(tc.expected, signingKeys.GPGPublicKeys)
		})
	}
}
