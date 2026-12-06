package storage

import (
	"encoding/json"
	"fmt"

	"github.com/boring-registry/boring-registry/pkg/core"
	"github.com/boring-registry/boring-registry/pkg/mirror"
	"github.com/boring-registry/boring-registry/pkg/module"
	"github.com/boring-registry/boring-registry/pkg/provider"
	"github.com/boring-registry/boring-registry/pkg/proxy"
)

const (
	DefaultModuleArchiveFormat = "tar.gz"
)

type Storage interface {
	provider.Storage
	module.Storage
	mirror.Storage
	proxy.Storage
}

// unmarshalSigningKeys tries to unmarshal the byte-array into core.SigningKeys, and if that fails into core.GPGPublicKey.
// A full core.SigningKeys is always returned for backward-compatibility reasons.
// If allowEmpty is true, an incomplete or missing signing key results in an empty core.SigningKeys instead of an error.
func unmarshalSigningKeys(b []byte, allowEmpty bool) (*core.SigningKeys, error) {
	// Try to unmarshal into SigningKeys. Will not error even if no attribute of the source will match in the destination
	var signingKeys core.SigningKeys
	if err := json.Unmarshal(b, &signingKeys); err != nil {
		return nil, err
	}

	// The SigningKey from the storage backend is not in the core.SigningKey format.
	// Therefore, we try to unmarshal into core.GPGPublicKey format for legacy reasons.
	if signingKeys.GPGPublicKeys == nil {
		var gpgPublicKey core.GPGPublicKey
		if err := json.Unmarshal(b, &gpgPublicKey); err != nil {
			return nil, err
		}

		signingKeys.GPGPublicKeys = []core.GPGPublicKey{}
		if gpgPublicKey.KeyID != "" && gpgPublicKey.ASCIIArmor != "" {
			signingKeys.GPGPublicKeys = append(signingKeys.GPGPublicKeys, gpgPublicKey)
		}
	}

	if allowEmpty {
		return &signingKeys, nil
	}

	if len(signingKeys.GPGPublicKeys) == 0 {
		return nil, fmt.Errorf("no signing key found")
	}
	for _, key := range signingKeys.GPGPublicKeys {
		if key.KeyID == "" || key.ASCIIArmor == "" {
			return nil, fmt.Errorf("the signing key key_id or ascii_armor is empty")
		}
	}

	return &signingKeys, nil
}
