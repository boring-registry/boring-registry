package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"path/filepath"
	"sync"
	"time"

	"github.com/boring-registry/boring-registry/pkg/core"
	"github.com/boring-registry/boring-registry/pkg/module"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/sas"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/service"
	"golang.org/x/sync/singleflight"
)

const (
	// azureUDCMinValidity is how long a user delegation key stays usable after the longest signed URL it signs expires
	azureUDCMinValidity = 4 * time.Hour
	// azureUDCMaxValidity is the maximum validity of a user delegation key allowed by Azure
	azureUDCMaxValidity = 7 * 24 * time.Hour
	// azureUDCClockSkew accounts for clock differences between the registry and Azure
	azureUDCClockSkew = 5 * time.Minute
	// azureUDCFetchTimeout bounds a user delegation key fetch, which is shared by all callers waiting on it
	azureUDCFetchTimeout = 30 * time.Second
)

// AzureStorage is a Storage implementation backed by Azure Blob Storage.
// AzureStorage implements module.Storage, provider.Storage, and mirror.Storage
type AzureStorage struct {
	client              *azblob.Client
	account             string
	container           string
	prefix              string
	moduleArchiveFormat string
	signedURLExpiry     time.Duration

	// getUDC fetches a user delegation credential. Defaults to the service client; overridden in tests.
	getUDC       func(ctx context.Context, info service.KeyInfo, o *service.GetUserDelegationCredentialOptions) (*service.UserDelegationCredential, error)
	udcMu        sync.Mutex // guards udc, udcExpiry, and udcRefreshAt only, never held across I/O
	udc          *service.UserDelegationCredential
	udcExpiry    time.Time
	udcRefreshAt time.Time // after this, the cached credential is still used but refreshed in the background
	udcGroup     singleflight.Group

	// sharedKeyCred is used to connect to Azurite in integration tests.
	// This should only be set for testing!
	sharedKeyCred *azblob.SharedKeyCredential
}

// GetModule retrieves information about a module from the Azure Storage.
func (s *AzureStorage) GetModule(ctx context.Context, namespace, name, provider, version string) (core.Module, error) {
	key := modulePath(s.prefix, namespace, name, provider, version, s.moduleArchiveFormat)

	exists, err := s.objectExists(ctx, key)
	if err != nil {
		return core.Module{}, err
	} else if !exists {
		return core.Module{}, module.ErrModuleNotFound
	}

	presigned, err := s.presignedURL(ctx, key)
	if err != nil {
		return core.Module{}, err
	}

	return core.Module{
		Namespace:   namespace,
		Name:        name,
		Provider:    provider,
		Version:     version,
		DownloadURL: presigned,
	}, nil
}

func (s *AzureStorage) ListModuleVersions(ctx context.Context, namespace, name, provider string) ([]core.Module, error) {
	prefix := modulePathPrefix(s.prefix, namespace, name, provider)

	var modules []core.Module
	pager := s.client.NewListBlobsFlatPager(s.container, &azblob.ListBlobsFlatOptions{
		Prefix: &prefix,
	})
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("%v: %w", module.ErrModuleListFailed, err)
		}

		for _, obj := range page.Segment.BlobItems {
			m, err := moduleFromObject(*obj.Name, s.moduleArchiveFormat)
			if err != nil {
				continue
			}

			m.DownloadURL, err = s.presignedURL(ctx, modulePath(prefix, m.Namespace, m.Name, m.Provider, m.Version, s.moduleArchiveFormat))
			if err != nil {
				return []core.Module{}, err
			}

			modules = append(modules, *m)
		}
	}

	return modules, nil
}

// UploadModule uploads a module to the Azure Storage.

func (s *AzureStorage) UploadModule(ctx context.Context, namespace, name, provider, version string, body io.Reader) (core.Module, error) {
	if namespace == "" {
		return core.Module{}, errors.New("namespace not defined")
	}

	if name == "" {
		return core.Module{}, errors.New("name not defined")
	}

	if provider == "" {
		return core.Module{}, errors.New("provider not defined")
	}

	if version == "" {
		return core.Module{}, errors.New("version not defined")
	}

	key := modulePath(s.prefix, namespace, name, provider, version, DefaultModuleArchiveFormat)

	if _, err := s.GetModule(ctx, namespace, name, provider, version); err == nil {
		return core.Module{}, fmt.Errorf("%w: %s", module.ErrModuleAlreadyExists, key)
	}

	if _, err := s.client.UploadStream(ctx, s.container, key, body, nil); err != nil {
		return core.Module{}, fmt.Errorf("%v: %w", module.ErrModuleUploadFailed, err)
	}

	m, err := s.GetModule(ctx, namespace, name, provider, version)
	if err != nil {
		return core.Module{}, fmt.Errorf("retrieving module after upload failed: %w", err)
	}
	return m, nil
}

// GetProvider retrieves information about a provider from the Azure Storage.
func (s *AzureStorage) getProvider(ctx context.Context, pt providerType, provider *core.Provider) (*core.Provider, error) {
	var archivePath, shasumPath, shasumSigPath string
	switch pt {
	case internalProviderType:
		archivePath, shasumPath, shasumSigPath = internalProviderPath(s.prefix, provider.Namespace, provider.Name, provider.Version, provider.OS, provider.Arch)
	case mirrorProviderType:
		archivePath, shasumPath, shasumSigPath = mirrorProviderPath(s.prefix, provider.Hostname, provider.Namespace, provider.Name, provider.Version, provider.OS, provider.Arch)
	}

	if exists, err := s.objectExists(ctx, archivePath); err != nil {
		return nil, err
	} else if !exists {
		return nil, core.NoMatchingProviderFound(provider)
	}

	var err error
	provider.DownloadURL, err = s.presignedURL(ctx, archivePath)
	if err != nil {
		return nil, err
	}
	provider.SHASumsURL, err = s.presignedURL(ctx, shasumPath)
	if err != nil {
		return nil, fmt.Errorf("failed to generate presigned url for %s: %w", shasumPath, err)
	}
	provider.SHASumsSignatureURL, err = s.presignedURL(ctx, shasumSigPath)
	if err != nil {
		return nil, err
	}

	shasumBytes, err := s.download(ctx, shasumPath)
	if err != nil {
		return nil, err
	}

	provider.Shasum, err = readSHASums(bytes.NewReader(shasumBytes), path.Base(archivePath))
	if err != nil {
		return nil, err
	}

	// Signing keys are only needed for internal providers, as the provider registry protocol serves them.
	// Mirrored providers are served via the provider network mirror protocol, which has no signing keys.
	// Not reading them avoids failing on a missing signing-keys.json in the mirror, e.g. after expiry through a lifecycle rule.
	if pt == internalProviderType {
		signingKeys, err := s.SigningKeys(ctx, provider.Namespace)
		if err != nil {
			return nil, err
		}
		provider.SigningKeys = *signingKeys
	}

	provider.Filename = path.Base(archivePath)
	return provider, nil
}

func (s *AzureStorage) GetProvider(ctx context.Context, namespace, name, version, os, arch string) (*core.Provider, error) {
	p, err := s.getProvider(ctx, internalProviderType, &core.Provider{
		Namespace: namespace,
		Name:      name,
		Version:   version,
		OS:        os,
		Arch:      arch,
	})
	return p, err
}

func (s *AzureStorage) GetMirroredProvider(ctx context.Context, provider *core.Provider) (*core.Provider, error) {
	return s.getProvider(ctx, mirrorProviderType, provider)
}

func (s *AzureStorage) listProviderVersions(ctx context.Context, pt providerType, provider *core.Provider) ([]*core.Provider, error) {
	prefix := providerStoragePrefix(s.prefix, pt, provider.Hostname, provider.Namespace, provider.Name)

	var providers []*core.Provider
	pager := s.client.NewListBlobsFlatPager(s.container, &azblob.ListBlobsFlatOptions{
		Prefix: &prefix,
	})
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to page next page: %w", err)
		}

		for _, obj := range page.Segment.BlobItems {
			p, err := core.NewProviderFromArchive(filepath.Base(*obj.Name))
			if err != nil {
				continue
			}

			if provider.Version != "" && provider.Version != p.Version {
				continue
			}

			p.Hostname = provider.Hostname
			p.Namespace = provider.Namespace
			archiveUrl, err := s.presignedURL(ctx, *obj.Name)
			if err != nil {
				return nil, err
			}
			p.DownloadURL = archiveUrl

			providers = append(providers, &p)
		}
	}

	if len(providers) == 0 {
		return nil, core.NoMatchingProviderFound(provider)
	}

	return providers, nil
}

func (s *AzureStorage) ListProviderVersions(ctx context.Context, namespace, name string) (*core.ProviderVersions, error) {
	providers, err := s.listProviderVersions(ctx, internalProviderType, &core.Provider{Namespace: namespace, Name: name})
	if err != nil {
		return nil, err
	}

	collection := NewCollection()
	for _, p := range providers {
		collection.Add(p)
	}
	return collection.List(), nil
}

func (s *AzureStorage) ListMirroredProviders(ctx context.Context, provider *core.Provider) ([]*core.Provider, error) {
	return s.listProviderVersions(ctx, mirrorProviderType, provider)
}

func (s *AzureStorage) UploadProviderReleaseFiles(ctx context.Context, namespace, name, filename string, file io.Reader) error {
	if namespace == "" {
		return fmt.Errorf("namespace argument is empty")
	}

	if name == "" {
		return fmt.Errorf("name argument is empty")
	}

	if filename == "" {
		return fmt.Errorf("filename argument is empty")
	}

	prefix := providerStoragePrefix(s.prefix, internalProviderType, "", namespace, name)
	key := filepath.Join(prefix, filename)
	return s.upload(ctx, key, file, false)
}

func (s *AzureStorage) signingKeys(ctx context.Context, pt providerType, hostname, namespace string) (*core.SigningKeys, error) {
	if namespace == "" {
		return nil, fmt.Errorf("namespace argument is empty")
	}
	key := signingKeysPath(s.prefix, pt, hostname, namespace)
	exists, err := s.objectExists(ctx, key)
	if err != nil {
		return nil, err
	} else if !exists {
		return nil, core.NewObjectNotFoundError(key)
	}

	signingKeysRaw, err := s.download(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("failed to download signing_keys.json for namespace %s: %w", namespace, err)
	}

	return unmarshalSigningKeys(signingKeysRaw)
}

// SigningKeys downloads the JSON placed in the namespace in Azure Blob Storage and unmarshals it into a core.SigningKeys
func (s *AzureStorage) SigningKeys(ctx context.Context, namespace string) (*core.SigningKeys, error) {
	return s.signingKeys(ctx, internalProviderType, "", namespace)
}

func (s *AzureStorage) MirroredSigningKeys(ctx context.Context, hostname, namespace string) (*core.SigningKeys, error) {
	return s.signingKeys(ctx, mirrorProviderType, hostname, namespace)
}

func (s *AzureStorage) uploadSigningKeys(ctx context.Context, pt providerType, hostname, namespace string, signingKeys *core.SigningKeys) error {
	b, err := json.Marshal(signingKeys)
	if err != nil {
		return err
	}
	key := signingKeysPath(s.prefix, pt, hostname, namespace)
	return s.upload(ctx, key, bytes.NewReader(b), true)
}

func (s *AzureStorage) UploadMirroredSigningKeys(ctx context.Context, hostname, namespace string, signingKeys *core.SigningKeys) error {
	return s.uploadSigningKeys(ctx, mirrorProviderType, hostname, namespace, signingKeys)
}

func (s *AzureStorage) MirroredSha256Sum(ctx context.Context, provider *core.Provider) (*core.Sha256Sums, error) {
	prefix := providerStoragePrefix(s.prefix, mirrorProviderType, provider.Hostname, provider.Namespace, provider.Name)
	key := filepath.Join(prefix, provider.ShasumFileName())
	shaSumBytes, err := s.download(ctx, key)
	if err != nil {
		return nil, errors.New("failed to download SHA256SUMS")
	}

	return core.NewSha256Sums(provider.ShasumFileName(), bytes.NewReader(shaSumBytes))
}

func (s *AzureStorage) UploadMirroredFile(ctx context.Context, provider *core.Provider, fileName string, reader io.Reader) error {
	prefix := providerStoragePrefix(s.prefix, mirrorProviderType, provider.Hostname, provider.Namespace, provider.Name)
	key := filepath.Join(prefix, fileName)
	return s.upload(ctx, key, reader, true)
}

// cachedUDC returns the cached user delegation credential, or nil if it would expire before a URL signed at now.
// refresh reports whether a usable credential is due to be replaced in the background.
func (s *AzureStorage) cachedUDC(now time.Time) (udc *service.UserDelegationCredential, refresh bool) {
	s.udcMu.Lock()
	defer s.udcMu.Unlock()
	if s.udc != nil && now.Add(s.signedURLExpiry+azureUDCClockSkew).Before(s.udcExpiry) {
		return s.udc, !now.Before(s.udcRefreshAt)
	}
	return nil, false
}

// userDelegationCredential returns a cached user delegation credential, and fetches a new one
// if the cached credential would expire before a URL signed now.
// Halfway through the credential's usable lifetime, a single background fetch replaces it while callers keep using it.
// Callers only wait on a fetch when there is no usable credential; concurrent callers then share a single fetch,
// and each stops waiting when its own context is done.
func (s *AzureStorage) userDelegationCredential(ctx context.Context) (*service.UserDelegationCredential, error) {
	udc, refresh := s.cachedUDC(time.Now().UTC())
	if udc != nil {
		if refresh {
			ch := s.udcGroup.DoChan("udc", s.fetchUDC(ctx))
			go func() {
				if r := <-ch; r.Err != nil {
					slog.Warn("failed to refresh user delegation credential, the cached credential is used until it expires", slog.String("error", r.Err.Error()))
				}
			}()
		}
		return udc, nil
	}

	select {
	case r := <-s.udcGroup.DoChan("udc", s.fetchUDC(ctx)):
		if r.Err != nil {
			return nil, r.Err
		}
		return r.Val.(*service.UserDelegationCredential), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// fetchUDC returns a singleflight function that fetches a user delegation credential and caches it.
func (s *AzureStorage) fetchUDC(ctx context.Context) func() (any, error) {
	return func() (any, error) {
		now := time.Now().UTC()
		// Another fetch may have finished between the cache check and this call
		if udc, refresh := s.cachedUDC(now); udc != nil && !refresh {
			return udc, nil
		}

		// Decouple from the caller's context, as the fetch is shared with every other waiting caller
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), azureUDCFetchTimeout)
		defer cancel()

		expiry := now.Add(min(s.signedURLExpiry+azureUDCMinValidity, azureUDCMaxValidity-azureUDCClockSkew))
		info := service.KeyInfo{
			Start:  to.Ptr(now.Add(-azureUDCClockSkew).Format(sas.TimeFormat)),
			Expiry: to.Ptr(expiry.Format(sas.TimeFormat)),
		}
		udc, err := s.getUDC(fetchCtx, info, nil)
		if err != nil {
			return nil, fmt.Errorf("failed to get user delegation credentials: %w", err)
		}

		// The credential is usable until a URL signed with it would outlive it
		usable := expiry.Sub(now) - s.signedURLExpiry - azureUDCClockSkew
		s.udcMu.Lock()
		s.udc, s.udcExpiry, s.udcRefreshAt = udc, expiry, now.Add(usable/2)
		s.udcMu.Unlock()
		return udc, nil
	}
}

func (s *AzureStorage) presignedURL(ctx context.Context, key string) (string, error) {
	blobSignatureValues := sas.BlobSignatureValues{
		Protocol:      sas.ProtocolHTTPS,
		ExpiryTime:    time.Now().Add(s.signedURLExpiry),
		Permissions:   to.Ptr(sas.BlobPermissions{Read: true}).String(),
		ContainerName: s.container,
		BlobName:      key,
	}

	var params sas.QueryParameters
	if s.sharedKeyCred == nil {
		udc, err := s.userDelegationCredential(ctx)
		if err != nil {
			return "", err
		}
		params, err = blobSignatureValues.SignWithUserDelegation(udc)
		if err != nil {
			return "", fmt.Errorf("failed to sign with user delegation: %w", err)
		}
	} else {
		// We generate a presigned URL using SharedKey-based SAS which is compatible with Azurite's authentication model
		var err error
		params, err = blobSignatureValues.SignWithSharedKey(s.sharedKeyCred)
		if err != nil {
			return "", fmt.Errorf("failed to sign with shared key: %w", err)
		}
	}

	url := fmt.Sprintf("%s?%s", s.client.ServiceClient().NewContainerClient(s.container).NewBlobClient(key).URL(), params.Encode())

	return url, nil
}

func (s *AzureStorage) objectExists(ctx context.Context, key string) (bool, error) {
	o := s.client.ServiceClient().NewContainerClient(s.container).NewBlobClient(key)
	_, err := o.GetProperties(ctx, nil)

	if bloberror.HasCode(err, bloberror.BlobNotFound) {
		return false, nil
	} else if err != nil {
		return false, err
	}

	return true, nil
}

func (s *AzureStorage) upload(ctx context.Context, key string, reader io.Reader, overwrite bool) error {
	if !overwrite {
		exists, err := s.objectExists(ctx, key)
		if err != nil {
			return err
		} else if exists {
			return fmt.Errorf("failed to upload key %s: %w", key, core.ErrObjectAlreadyExists)
		}
	}

	if _, err := s.client.UploadStream(ctx, s.container, key, reader, nil); err != nil {
		return fmt.Errorf("failed to upload: %w", err)
	}

	return nil
}

func (s *AzureStorage) download(ctx context.Context, key string) ([]byte, error) {
	r, err := s.client.DownloadStream(ctx, s.container, key, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to download %s: %w", key, err)
	}

	data, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}

	return data, nil
}

func (s *AzureStorage) GetDownloadUrl(ctx context.Context, url string) (string, error) {
	return fmt.Sprintf("%s%s", s.client.URL(), url), nil
}

// AzureStorageOption provides additional options for the AzureStorage.
type AzureStorageOption func(*AzureStorage)

// WithAzureStoragePrefix configures the azure storage to work under a given prefix.
func WithAzureStoragePrefix(prefix string) AzureStorageOption {
	return func(s *AzureStorage) {
		s.prefix = prefix
	}
}

// WithAzureStorageArchiveFormat configures the module archive format (zip, tar, tgz, etc.)
func WithAzureStorageArchiveFormat(archiveFormat string) AzureStorageOption {
	return func(s *AzureStorage) {
		s.moduleArchiveFormat = archiveFormat
	}
}

// WithAzureStorageSignedUrlExpiry configures the duration until the signed url expires
func WithAzureStorageSignedUrlExpiry(t time.Duration) AzureStorageOption {
	return func(s *AzureStorage) {
		s.signedURLExpiry = t
	}
}

// NewAzureStorage returns a fully initialized Azure Storage.
func NewAzureStorage(account string, container string, options ...AzureStorageOption) (Storage, error) {
	s := &AzureStorage{
		account:   account,
		container: container,
	}

	for _, option := range options {
		option(s)
	}

	// A signed URL must not outlive the user delegation key that signs it. The key is requested for the signed URL expiry
	// plus azureUDCMinValidity, capped at the Azure maximum minus the clock skew. Rejecting expiries that would hit the cap
	// keeps every key usable for azureUDCMinValidity minus the clock skew, instead of a lifetime that shrinks to zero.
	if maxExpiry := azureUDCMaxValidity - azureUDCClockSkew - azureUDCMinValidity; s.signedURLExpiry > maxExpiry {
		return nil, fmt.Errorf("signed URL expiry %s exceeds the Azure user delegation key maximum of %s", s.signedURLExpiry, maxExpiry)
	}

	url := fmt.Sprintf("https://%s.blob.core.windows.net/", account)

	cred, err := azidentity.NewDefaultAzureCredential(nil)
	if err != nil {
		return nil, err
	}

	client, err := azblob.NewClient(url, cred, nil)
	if err != nil {
		return nil, err
	}

	s.client = client
	s.getUDC = client.ServiceClient().GetUserDelegationCredential

	return s, nil
}

// NewAzuriteStorage creates a storage instance for testing with Azurite.
// It uses SharedKeyCredential instead of OAuth, which is required for Azurite compatibility.
func NewAzuriteStorage(client *azblob.Client, sharedKeyCred *azblob.SharedKeyCredential, account, container, prefix, moduleArchiveFormat string, signedURLExpiry time.Duration) Storage {
	return &AzureStorage{
		client:              client,
		account:             account,
		container:           container,
		prefix:              prefix,
		moduleArchiveFormat: moduleArchiveFormat,
		signedURLExpiry:     signedURLExpiry,
		sharedKeyCred:       sharedKeyCred,
		getUDC:              client.ServiceClient().GetUserDelegationCredential,
	}
}

// listKeys returns every object key under the prefix
func (s *AzureStorage) listKeys(ctx context.Context, prefix string) ([]string, error) {
	var keys []string
	pager := s.client.NewListBlobsFlatPager(s.container, &azblob.ListBlobsFlatOptions{
		Prefix: &prefix,
	})
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, obj := range page.Segment.BlobItems {
			keys = append(keys, *obj.Name)
		}
	}
	return keys, nil
}

// ListAllModules returns every module version in the storage
func (s *AzureStorage) ListAllModules(ctx context.Context) ([]core.Module, error) {
	keys, err := s.listKeys(ctx, listPrefix(s.prefix, string(internalModuleType)))
	if err != nil {
		return nil, fmt.Errorf("%v: %w", module.ErrModuleListFailed, err)
	}
	return modulesFromKeys(keys, s.moduleArchiveFormat), nil
}

// ListAllProviders returns every internal provider archive in the storage
func (s *AzureStorage) ListAllProviders(ctx context.Context) ([]*core.Provider, error) {
	keys, err := s.listKeys(ctx, listPrefix(s.prefix, string(internalProviderType)))
	if err != nil {
		return nil, fmt.Errorf("failed to list providers: %w", err)
	}
	return providersFromKeys(keys, s.prefix, internalProviderType), nil
}

// ListAllMirroredProviders returns every mirrored provider archive in the storage
func (s *AzureStorage) ListAllMirroredProviders(ctx context.Context) ([]*core.Provider, error) {
	keys, err := s.listKeys(ctx, listPrefix(s.prefix, string(mirrorProviderType)))
	if err != nil {
		return nil, fmt.Errorf("failed to list providers: %w", err)
	}
	return providersFromKeys(keys, s.prefix, mirrorProviderType), nil
}

// ModuleArchive returns the raw module archive
func (s *AzureStorage) ModuleArchive(ctx context.Context, namespace, name, provider, version string) ([]byte, error) {
	key := modulePath(s.prefix, namespace, name, provider, version, s.moduleArchiveFormat)
	exists, err := s.objectExists(ctx, key)
	if err != nil {
		return nil, err
	} else if !exists {
		return nil, module.ErrModuleNotFound
	}
	return s.download(ctx, key)
}
