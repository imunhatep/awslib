// Package metrics holds the Prometheus metrics awslib records.
//
// Every metric exists from package load, so recording one is always safe and needs
// no guard. Nothing is exported until InitMetrics registers them: a program that
// never calls it records into metrics nobody collects, at the cost of a label lookup
// and an atomic add per observation.
package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
)

const AwslibSubsystem = "awslib"

var AwsApiDurationBuckets = []float64{.01, .1, .5, 1, 10, 30, 60, 120}

// rateLimitBucketLabels identify one token bucket of the rate limiter. region is
// "global" for a service with one endpoint; bucket is the operation, a named bucket
// several operations share, or "*" for the bucket every operation of the service
// draws from. The request counter and the limit gauges share these labels, so
// rate(requests) / rps is the bucket's utilisation of what the limiter allows.
var rateLimitBucketLabels = []string{"account_id", "region", "aws_service", "bucket"}

// AwsMetricsEnabled reports whether InitMetrics registered the metrics. Recording
// does not depend on it.
var AwsMetricsEnabled bool

// Metric names carry no prefix here: InitMetrics adds "<subsystem>_" when it
// registers them, e.g. cloudevo_aws_api_request_count.
var (
	AwsApiRequests = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "api_request_count",
			Help: "number of aws api requests",
		},
		[]string{"account_id", "region", "resource_type", "method"},
	)

	AwsApiRequestErrors = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "api_error_count",
			Help: "number of aws api requests ended up with error",
		},
		[]string{"account_id", "region", "resource_type", "method"},
	)

	AwsApiResourcesFetched = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "api_fetched_resources_count",
			Help: "number of aws resources fetched through api",
		},
		[]string{"account_id", "region", "resource_type", "method"},
	)

	AwsRepoCallDuration = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "repo_call_duration",
			Help:    "time elapsed to process aws repository call in seconds",
			Buckets: AwsApiDurationBuckets,
		},
		[]string{"account_id", "region", "resource_type", "method"},
	)

	AwsPoolResourcePerRegionCount = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "resources_pool_resource_count",
			Help: "AWS resources stored in resource pool per region",
		},
		[]string{"account_id", "region", "resource_type"},
	)

	AwsObserverExecutionCount = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "resources_observer_execution_count",
			Help: "AWS observer executions count",
		},
		[]string{"resource_type"},
	)

	AwsObserverResourceQueueFull = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "resources_resource_queue_full_count",
			Help: "AWS resources producer resources skipped cause queue is full",
		},
		[]string{"resource_type"},
	)

	AwsResourceCacheRead = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "resources_resource_cache_read_count",
			Help: "Number of aws resources cache reads",
		},
		[]string{"ns", "name", "store"},
	)

	AwsResourceCacheWrite = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "resources_resource_cache_write_count",
			Help: "Number of aws resources cache writes",
		},
		[]string{"ns", "name", "store"},
	)

	AwsResourceCacheHit = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "resources_resource_cache_hits",
			Help: "Number of aws resources cache hits",
		},
		[]string{"ns", "name", "store"},
	)

	AwsResourceCacheError = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "resources_resource_cache_error_count",
			Help: "Number of cache related errors in reconciler",
		},
		[]string{"ns", "name", "store"},
	)

	AwsRateLimitWaits = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "api_rate_limit_wait_count",
			Help: "number of aws api request attempts delayed by the client-side rate limiter",
		},
		[]string{"account_id", "region", "aws_service", "operation"},
	)

	AwsRateLimitWaitSeconds = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "api_rate_limit_wait_seconds",
			Help: "total time aws api request attempts waited for the client-side rate limiter",
		},
		[]string{"account_id", "region", "aws_service", "operation"},
	)

	AwsRateLimitRequests = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "api_rate_limit_request_count",
			Help: "number of aws api request attempts, retries included, that took a token from a rate limiter bucket",
		},
		rateLimitBucketLabels,
	)

	AwsRateLimitRPS = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "api_rate_limit_rps",
			Help: "sustained requests per second a rate limiter bucket allows: the documented quota times the configured share",
		},
		rateLimitBucketLabels,
	)

	AwsRateLimitBurst = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "api_rate_limit_burst",
			Help: "requests a rate limiter bucket allows at once: the documented burst times the configured share",
		},
		rateLimitBucketLabels,
	)

	AwsRateLimitQuotaRPS = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "api_rate_limit_quota_rps",
			Help: "sustained requests per second AWS documents for the quota behind a rate limiter bucket, shared with everything else in the account",
		},
		rateLimitBucketLabels,
	)

	AwsApiThrottled = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "api_throttled_count",
			Help: "number of aws api request attempts AWS rejected as throttled",
		},
		[]string{"account_id", "region", "aws_service", "operation"},
	)
)

// collectors lists every metric InitMetrics registers.
func collectors() []prometheus.Collector {
	return []prometheus.Collector{
		// repository
		AwsApiRequests,
		AwsApiRequestErrors,
		AwsApiResourcesFetched,
		AwsRepoCallDuration,

		// middleware/pool
		AwsPoolResourcePerRegionCount,

		// observer
		AwsObserverExecutionCount,
		AwsObserverResourceQueueFull,

		// datacache
		AwsResourceCacheRead,
		AwsResourceCacheWrite,
		AwsResourceCacheHit,
		AwsResourceCacheError,

		// rate limiter
		AwsRateLimitWaits,
		AwsRateLimitWaitSeconds,
		AwsRateLimitRequests,
		AwsRateLimitRPS,
		AwsRateLimitBurst,
		AwsRateLimitQuotaRPS,
		AwsApiThrottled,
	}
}

// InitMetrics registers the metrics with the default Prometheus registry, each name
// prefixed with "<subsystem>_". Call it once: a second call panics, as the names are
// taken. Values recorded before the call are kept and exported from then on.
func InitMetrics(subsystem string) {
	registerMetrics(prometheus.DefaultRegisterer, subsystem)
}

func registerMetrics(registerer prometheus.Registerer, subsystem string) {
	if subsystem != "" {
		registerer = prometheus.WrapRegistererWithPrefix(subsystem+"_", registerer)
	}

	registerer.MustRegister(collectors()...)

	AwsMetricsEnabled = true
}
