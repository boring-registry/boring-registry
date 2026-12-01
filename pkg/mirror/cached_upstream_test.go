package mirror

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/boring-registry/boring-registry/pkg/core"
	o11y "github.com/boring-registry/boring-registry/pkg/observability"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

// Unregistered counters, so the test does not touch the global registry.
func newTestMirrorMetrics() *o11y.MirrorMetrics {
	versionsLabels := []string{o11y.HostnameLabel, o11y.NamespaceLabel, o11y.NameLabel}
	providerLabels := []string{o11y.HostnameLabel, o11y.NamespaceLabel, o11y.NameLabel, o11y.VersionLabel, o11y.OsLabel, o11y.ArchLabel}
	shaSumsLabels := []string{o11y.HostnameLabel, o11y.NamespaceLabel, o11y.NameLabel, o11y.VersionLabel}
	return &o11y.MirrorMetrics{
		ListProviderVersionsCacheHit:  prometheus.NewCounterVec(prometheus.CounterOpts{Name: "versions_hit"}, versionsLabels),
		ListProviderVersionsCacheMiss: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "versions_miss"}, versionsLabels),
		GetProviderCacheHit:           prometheus.NewCounterVec(prometheus.CounterOpts{Name: "provider_hit"}, providerLabels),
		GetProviderCacheMiss:          prometheus.NewCounterVec(prometheus.CounterOpts{Name: "provider_miss"}, providerLabels),
		GetShaSumsCacheHit:            prometheus.NewCounterVec(prometheus.CounterOpts{Name: "sha_sums_hit"}, shaSumsLabels),
		GetShaSumsCacheMiss:           prometheus.NewCounterVec(prometheus.CounterOpts{Name: "sha_sums_miss"}, shaSumsLabels),
	}
}

func counterValue(t *testing.T, vec *prometheus.CounterVec, labels prometheus.Labels) float64 {
	t.Helper()
	m := &dto.Metric{}
	if err := vec.With(labels).Write(m); err != nil {
		t.Fatalf("reading counter: %v", err)
	}
	return m.GetCounter().GetValue()
}

func Test_cachedUpstreamProvider_cacheMetrics(t *testing.T) {
	provider := &core.Provider{
		Hostname:  "registry.opentofu.org",
		Namespace: "hashicorp",
		Name:      "random",
		Version:   "1.0.0",
		OS:        "linux",
		Arch:      "amd64",
	}
	versionsLabels := prometheus.Labels{
		o11y.HostnameLabel:  provider.Hostname,
		o11y.NamespaceLabel: provider.Namespace,
		o11y.NameLabel:      provider.Name,
	}
	providerLabels := prometheus.Labels{
		o11y.HostnameLabel:  provider.Hostname,
		o11y.NamespaceLabel: provider.Namespace,
		o11y.NameLabel:      provider.Name,
		o11y.VersionLabel:   provider.Version,
		o11y.OsLabel:        provider.OS,
		o11y.ArchLabel:      provider.Arch,
	}
	shaSumsLabels := prometheus.Labels{
		o11y.HostnameLabel:  provider.Hostname,
		o11y.NamespaceLabel: provider.Namespace,
		o11y.NameLabel:      provider.Name,
		o11y.VersionLabel:   provider.Version,
	}

	caches := []struct {
		name   string
		lookup func(c *cachedUpstreamProvider) error
		hit    func(m *o11y.MirrorMetrics) *prometheus.CounterVec
		miss   func(m *o11y.MirrorMetrics) *prometheus.CounterVec
		labels prometheus.Labels
	}{
		{
			name: "listProviderVersions",
			lookup: func(c *cachedUpstreamProvider) error {
				_, err := c.listProviderVersions(context.Background(), provider)
				return err
			},
			hit:    func(m *o11y.MirrorMetrics) *prometheus.CounterVec { return m.ListProviderVersionsCacheHit },
			miss:   func(m *o11y.MirrorMetrics) *prometheus.CounterVec { return m.ListProviderVersionsCacheMiss },
			labels: versionsLabels,
		},
		{
			name: "getProvider",
			lookup: func(c *cachedUpstreamProvider) error {
				_, err := c.getProvider(context.Background(), provider)
				return err
			},
			hit:    func(m *o11y.MirrorMetrics) *prometheus.CounterVec { return m.GetProviderCacheHit },
			miss:   func(m *o11y.MirrorMetrics) *prometheus.CounterVec { return m.GetProviderCacheMiss },
			labels: providerLabels,
		},
		{
			name: "shaSums",
			lookup: func(c *cachedUpstreamProvider) error {
				_, err := c.shaSums(context.Background(), provider)
				return err
			},
			hit:    func(m *o11y.MirrorMetrics) *prometheus.CounterVec { return m.GetShaSumsCacheHit },
			miss:   func(m *o11y.MirrorMetrics) *prometheus.CounterVec { return m.GetShaSumsCacheMiss },
			labels: shaSumsLabels,
		},
	}

	outcomes := []struct {
		name          string
		upstreamErr   error
		wantUpstream  int
		wantHits      float64
		wantMisses    float64
		wantLookupErr bool
	}{
		// The first lookup misses and fills the cache, the following ones hit.
		{name: "upstream succeeds", wantUpstream: 1, wantHits: 1, wantMisses: 1},
		// Failed upstream responses are not cached, so every lookup misses.
		{name: "upstream fails", upstreamErr: errors.New("upstream unavailable"), wantUpstream: 2, wantHits: 0, wantMisses: 2, wantLookupErr: true},
	}

	for _, cache := range caches {
		for _, outcome := range outcomes {
			t.Run(cache.name+"/"+outcome.name, func(t *testing.T) {
				upstreamCalls := 0
				upstream := &mockedUpstreamProvider{
					customListProviderVersions: func(ctx context.Context, provider *core.Provider) (*core.ProviderVersions, error) {
						upstreamCalls++
						if outcome.upstreamErr != nil {
							return nil, outcome.upstreamErr
						}
						return &core.ProviderVersions{Versions: []core.ProviderVersion{{Version: "1.0.0"}}}, nil
					},
					customGetProvider: func(ctx context.Context, provider *core.Provider) (*core.Provider, error) {
						upstreamCalls++
						if outcome.upstreamErr != nil {
							return nil, outcome.upstreamErr
						}
						return provider.Clone(), nil
					},
					customShaSums: func(ctx context.Context, provider *core.Provider) (*core.Sha256Sums, error) {
						upstreamCalls++
						if outcome.upstreamErr != nil {
							return nil, outcome.upstreamErr
						}
						return &core.Sha256Sums{Entries: map[string][]byte{"a.zip": {0x01}}}, nil
					},
				}
				metrics := newTestMirrorMetrics()
				cached, err := newCachedUpstreamProvider(upstream, CacheConfig{Enabled: true, TTL: time.Hour, MaxSizeMB: 1}, metrics)
				if err != nil {
					t.Fatalf("creating the cached upstream: %v", err)
				}

				for i := 0; i < 2; i++ {
					err := cache.lookup(cached)
					if (err != nil) != outcome.wantLookupErr {
						t.Fatalf("lookup %d: error = %v, want error %v", i, err, outcome.wantLookupErr)
					}
				}

				if upstreamCalls != outcome.wantUpstream {
					t.Errorf("upstream calls = %d, want %d", upstreamCalls, outcome.wantUpstream)
				}
				if got := counterValue(t, cache.hit(metrics), cache.labels); got != outcome.wantHits {
					t.Errorf("cache hits = %v, want %v", got, outcome.wantHits)
				}
				if got := counterValue(t, cache.miss(metrics), cache.labels); got != outcome.wantMisses {
					t.Errorf("cache misses = %v, want %v", got, outcome.wantMisses)
				}
			})
		}
	}
}
