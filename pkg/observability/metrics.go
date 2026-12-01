package observability

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

const (
	HostnameLabel     = "hostname"
	NamespaceLabel    = "namespace"
	NameLabel         = "name"
	ProviderLabel     = "provider"
	VersionLabel      = "version"
	OsLabel           = "os"
	ArchLabel         = "arch"
	ProxyFailureLabel = "failure"

	ProxyFailureUrl      = "bad-url"
	ProxyFailureRequest  = "invalid-request"
	ProxyFailureDownload = "download"
)

type ServerMetrics struct {
	Mirror   *MirrorMetrics
	Module   *ModuleMetrics
	Provider *ProviderMetrics
	Proxy    *ProxyMetrics
	Http     *HttpMetrics
}
type MirrorMetrics struct {
	ListProviderVersions     *prometheus.CounterVec
	ListProviderInstallation *prometheus.CounterVec
	RetrieveProviderArchive  *prometheus.CounterVec

	// These counters refer to the in-memory cache of upstream registry responses, enabled with --network-mirror-pull-through-cache-enabled.
	// It is separate from the storage backend (S3, GCS or Azure Blob Storage) in which the mirror keeps its copies of provider archives.
	// So a cache miss does not mean that a provider is missing from storage, and a hit does not mean that it was served from storage.
	ListProviderVersionsCacheHit  *prometheus.CounterVec
	ListProviderVersionsCacheMiss *prometheus.CounterVec
	GetProviderCacheHit           *prometheus.CounterVec
	GetProviderCacheMiss          *prometheus.CounterVec
	GetShaSumsCacheHit            *prometheus.CounterVec
	GetShaSumsCacheMiss           *prometheus.CounterVec
}
type ModuleMetrics struct {
	ListVersions *prometheus.CounterVec
	Download     *prometheus.CounterVec
}
type ProviderMetrics struct {
	ListVersions *prometheus.CounterVec
	Download     *prometheus.CounterVec
}
type ProxyMetrics struct {
	Download *prometheus.CounterVec
	Failure  *prometheus.CounterVec
}
type HttpMetrics struct {
	RequestsTotal   *prometheus.CounterVec
	RequestDuration *prometheus.HistogramVec
	RequestSize     *prometheus.SummaryVec
	ResponseSize    *prometheus.SummaryVec
}

func NewMetrics(buckets []float64) *ServerMetrics {
	boringNamespace := "boring_registry"
	httpNamespace := "http"

	mirrorsSubsystem := "mirrors"
	providersSubsystem := "providers"
	proxySubsystem := "proxy"
	modulesSubsystem := "modules"
	requestSubsystem := "request"
	responseSubsystem := "response"

	if buckets == nil {
		buckets = prometheus.ExponentialBuckets(0.05, 1.6, 10)
	}

	metrics := &ServerMetrics{
		Mirror: &MirrorMetrics{
			ListProviderVersions: promauto.NewCounterVec(
				prometheus.CounterOpts{
					Namespace: boringNamespace,
					Subsystem: mirrorsSubsystem,
					Name:      "list_provider_versions_total",
					Help:      "The total number of provider versions requests by mirror",
				},
				[]string{HostnameLabel, NamespaceLabel, NameLabel},
			),
			ListProviderVersionsCacheHit: promauto.NewCounterVec(
				prometheus.CounterOpts{
					Namespace: boringNamespace,
					Subsystem: mirrorsSubsystem,
					Name:      "list_provider_versions_cache_hit_total",
					Help:      "The total number of cache hit for provider versions requests by mirror",
				},
				[]string{HostnameLabel, NamespaceLabel, NameLabel},
			),
			ListProviderVersionsCacheMiss: promauto.NewCounterVec(
				prometheus.CounterOpts{
					Namespace: boringNamespace,
					Subsystem: mirrorsSubsystem,
					Name:      "list_provider_versions_cache_miss_total",
					Help:      "The total number of cache misses for provider versions lookups by mirror, each triggering a request to the upstream registry",
				},
				[]string{HostnameLabel, NamespaceLabel, NameLabel},
			),
			ListProviderInstallation: promauto.NewCounterVec(
				prometheus.CounterOpts{
					Namespace: boringNamespace,
					Subsystem: mirrorsSubsystem,
					Name:      "list_provider_installations_total",
					Help:      "The total number of provider installations requests by mirror",
				},
				[]string{HostnameLabel, NamespaceLabel, NameLabel, VersionLabel},
			),
			RetrieveProviderArchive: promauto.NewCounterVec(
				prometheus.CounterOpts{
					Namespace: boringNamespace,
					Subsystem: mirrorsSubsystem,
					Name:      "download_version_total",
					Help:      "The total number of provider retrieve requests by mirror",
				},
				[]string{HostnameLabel, NamespaceLabel, NameLabel, VersionLabel, OsLabel, ArchLabel},
			),
			GetProviderCacheHit: promauto.NewCounterVec(
				prometheus.CounterOpts{
					Namespace: boringNamespace,
					Subsystem: mirrorsSubsystem,
					Name:      "download_version_cache_hit_total",
					Help:      "The total number of cache hit for provider retrieve requests by mirror",
				},
				[]string{HostnameLabel, NamespaceLabel, NameLabel, VersionLabel, OsLabel, ArchLabel},
			),
			GetProviderCacheMiss: promauto.NewCounterVec(
				prometheus.CounterOpts{
					Namespace: boringNamespace,
					Subsystem: mirrorsSubsystem,
					Name:      "download_version_cache_miss_total",
					Help:      "The total number of cache misses for provider download lookups by mirror, each triggering a request to the upstream registry",
				},
				[]string{HostnameLabel, NamespaceLabel, NameLabel, VersionLabel, OsLabel, ArchLabel},
			),
			GetShaSumsCacheHit: promauto.NewCounterVec(
				prometheus.CounterOpts{
					Namespace: boringNamespace,
					Subsystem: mirrorsSubsystem,
					Name:      "download_sha_sums_cache_hit_total",
					Help:      "The total number of cache hit for provider version's SHA sums file",
				},
				[]string{HostnameLabel, NamespaceLabel, NameLabel, VersionLabel},
			),
			GetShaSumsCacheMiss: promauto.NewCounterVec(
				prometheus.CounterOpts{
					Namespace: boringNamespace,
					Subsystem: mirrorsSubsystem,
					Name:      "download_sha_sums_cache_miss_total",
					Help:      "The total number of cache misses for provider version's SHA sums file lookups by mirror, each triggering a request to the upstream registry",
				},
				[]string{HostnameLabel, NamespaceLabel, NameLabel, VersionLabel},
			),
		},
		Provider: &ProviderMetrics{
			ListVersions: promauto.NewCounterVec(
				prometheus.CounterOpts{
					Namespace: boringNamespace,
					Subsystem: providersSubsystem,
					Name:      "list_versions_total",
					Help:      "The total number of provider versions requests",
				},
				[]string{NamespaceLabel, NameLabel},
			),
			Download: promauto.NewCounterVec(
				prometheus.CounterOpts{
					Namespace: boringNamespace,
					Subsystem: providersSubsystem,
					Name:      "download_version_total",
					Help:      "The total number of provider download requests",
				},
				[]string{NamespaceLabel, NameLabel, VersionLabel, OsLabel, ArchLabel},
			),
		},
		Module: &ModuleMetrics{
			ListVersions: promauto.NewCounterVec(
				prometheus.CounterOpts{
					Namespace: boringNamespace,
					Subsystem: modulesSubsystem,
					Name:      "list_versions_total",
					Help:      "The total number of module versions requests",
				},
				[]string{NamespaceLabel, NameLabel, ProviderLabel},
			),
			Download: promauto.NewCounterVec(
				prometheus.CounterOpts{
					Namespace: boringNamespace,
					Subsystem: modulesSubsystem,
					Name:      "download_version_total",
					Help:      "The total number of module download requests",
				},
				[]string{NamespaceLabel, NameLabel, ProviderLabel, VersionLabel},
			),
		},
		Proxy: &ProxyMetrics{
			Download: promauto.NewCounterVec(
				prometheus.CounterOpts{
					Namespace: boringNamespace,
					Subsystem: proxySubsystem,
					Name:      "download_total",
					Help:      "The total number of download requests",
				},
				[]string{},
			),
			Failure: promauto.NewCounterVec(
				prometheus.CounterOpts{
					Namespace: boringNamespace,
					Subsystem: proxySubsystem,
					Name:      "download_failure_total",
					Help:      "The total number of download failures",
				},
				[]string{ProxyFailureLabel},
			),
		},
		Http: &HttpMetrics{
			RequestsTotal: promauto.NewCounterVec(
				prometheus.CounterOpts{
					Namespace: httpNamespace,
					Subsystem: requestSubsystem,
					Name:      "total",
					Help:      "The total number of HTTP requests",
				}, []string{"method", "code"},
			),
			RequestDuration: promauto.NewHistogramVec(
				prometheus.HistogramOpts{
					Namespace: httpNamespace,
					Subsystem: requestSubsystem,
					Name:      "duration_seconds",
					Help:      "The HTTP request latencies in seconds",
					Buckets:   buckets,
				},
				[]string{"method", "code"},
			),
			RequestSize: promauto.NewSummaryVec(
				prometheus.SummaryOpts{
					Namespace: httpNamespace,
					Subsystem: requestSubsystem,
					Name:      "size_bytes",
					Help:      "The HTTP request sizes in bytes",
				},
				[]string{"method", "code"},
			),
			ResponseSize: promauto.NewSummaryVec(
				prometheus.SummaryOpts{
					Namespace: httpNamespace,
					Subsystem: responseSubsystem,
					Name:      "size_bytes",
					Help:      "The HTTP reponse sizes in bytes",
				},
				[]string{"method", "code"},
			),
		},
	}

	return metrics
}
