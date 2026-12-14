package storage

import (
	"bufio"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/boring-registry/boring-registry/pkg/core"
)

const (
	internalProviderType = providerType("providers")
	mirrorProviderType   = providerType("mirror/providers")
	internalModuleType   = moduleType("modules")

	SigningKeyFileName = "signing-keys.json"
)

type providerType string
type moduleType string

// providerStoragePrefix returns a prefix in the form of either <prefix>/providers/<namespace>/<name>
// or <prefix>/mirror/providers/<hostname>/<namespace>/<name> prefix
func providerStoragePrefix(prefix string, t providerType, hostname, namespace, name string) string {
	if t == mirrorProviderType && hostname == "" {
		panic("hostname must not be empty for mirrored provider storage")
	}

	if namespace == "" {
		panic("namespace is empty")
	} else if name == "" {
		panic("name is empty")
	}

	// Overwrite hostname in case it's non-empty as we want to omit it
	if t == internalProviderType {
		hostname = ""
	}

	return path.Clean(path.Join(prefix, string(t), hostname, namespace, name))
}

// internal function
func providerPath(prefix string, t providerType, hostname, namespace, name, version, os, arch string) (string, string, string) {
	provider := core.Provider{
		Name:    name,
		Version: version,
		OS:      os,
		Arch:    arch,
	}

	p := providerStoragePrefix(prefix, t, hostname, namespace, name)
	return path.Join(p, provider.ArchiveFileName()), path.Join(p, provider.ShasumFileName()), path.Join(p, provider.ShasumSignatureFileName())
}

// internalProviderPath returns a full path to an internal provider archive
func internalProviderPath(prefix, namespace, name, version, os, arch string) (string, string, string) {
	return providerPath(prefix, internalProviderType, "", namespace, name, version, os, arch)
}

// mirrorProviderPath returns a full path to a mirrored provider archive
func mirrorProviderPath(prefix, hostname, namespace, name, version, os, arch string) (string, string, string) {
	return providerPath(prefix, mirrorProviderType, hostname, namespace, name, version, os, arch)
}

// modulePathPrefix returns a <prefix>/modules/<namespace>/<name>/<provider>/ prefix
func modulePathPrefix(prefix, namespace, name, provider string) string {
	// Object storage lists every key that starts with the prefix as a string, and doesn't treat it as a directory.
	// Without the trailing slash, listing ".../vpc/cloud" would therefore also return keys under ".../vpc/cloud-beta/".
	return path.Join(prefix, string(internalModuleType), namespace, name, provider) + "/"
}

func modulePath(prefix, namespace, name, provider, version, archiveFormat string) string {
	f := fmt.Sprintf("%s-%s-%s-%s.%s", namespace, name, provider, version, archiveFormat)
	return path.Join(modulePathPrefix(prefix, namespace, name, provider), f)
}

func signingKeysPath(prefix string, pt providerType, hostname, namespace string) string {
	return path.Join(
		prefix,
		string(pt),
		hostname,
		namespace,
		SigningKeyFileName,
	)
}

func readSHASums(r io.Reader, name string) (string, error) {
	scanner := bufio.NewScanner(r)

	sha := ""
	for scanner.Scan() {
		parts := strings.Split(scanner.Text(), " ")
		if len(parts) != 3 {
			continue
		}

		if parts[2] == name {
			sha = parts[0]
			break
		}
	}

	if sha == "" {
		return "", fmt.Errorf("did not find package: %s in shasums file", name)
	}

	return sha, nil
}

func moduleFromObject(key string, fileExtension string) (*core.Module, error) {
	dir, file := path.Split(key)

	// The directory is <prefix>/modules/<namespace>/<name>/<provider>, and the prefix can contain a "modules" segment as well.
	// Therefore, count from the end instead of searching for the first "modules" segment.
	dirParts := strings.Split(strings.TrimSuffix(dir, "/"), "/")
	if len(dirParts) < 4 || dirParts[len(dirParts)-4] != string(internalModuleType) {
		return nil, fmt.Errorf("module key is invalid: expected <prefix>/%s/<namespace>/<name>/<provider> as directory", internalModuleType)
	}
	dirParts = dirParts[len(dirParts)-3:]

	fileExtension = fmt.Sprintf(".%s", fileExtension) // Add the dot to the file extension
	if !strings.HasSuffix(file, fileExtension) {
		return nil, fmt.Errorf("expected file extension \"%s\" but found \"%s\"", fileExtension, path.Ext(file))
	}
	file = strings.TrimSuffix(file, fileExtension) // Remove the file extension

	filePrefix := fmt.Sprintf("%s-%s-%s-", dirParts[0], dirParts[1], dirParts[2])
	if !strings.HasPrefix(file, filePrefix) {
		return nil, fmt.Errorf("expected file prefix \"%s\" but file is \"%s\"", filePrefix, file)
	}
	version := strings.TrimPrefix(file, filePrefix) // Remove everything up to the version
	if version == "" {
		return nil, fmt.Errorf("module key is invalid, could not parse version")
	}

	return &core.Module{
		Namespace: dirParts[0],
		Name:      dirParts[1],
		Provider:  dirParts[2],
		Version:   version,
	}, nil
}
