# Monitoring

The library instruments every AWS call, the parallel fetcher and the cache with
Prometheus metrics.

## Enabling

Every metric exists from package load and is always recorded. No call site checks a
flag. `metrics.InitMetrics` registers the metrics with the default Prometheus registry
and sets `metrics.AwsMetricsEnabled`. Its argument prefixes every metric name below
with `<argument>_`:

```go
import "github.com/imunhatep/awslib/metrics"

metrics.InitMetrics("cloudevo_aws") // -> cloudevo_aws_api_request_count, ...
```

Then expose the default registry on the handler your service already serves `/metrics`
from. Call `InitMetrics` once. A second call panics because the names are already
registered. Values recorded before the call are kept, and are exported from then on.
This is why recording does not wait for registration: a rate limiter bucket publishes
its limits once, when it is created, and that can happen before `InitMetrics`.

A program that never calls `InitMetrics` still records. The cost is a label lookup and
an atomic add per observation, plus one series per label set. The labels are bounded:
accounts × regions × resource types × methods for the API metrics, and namespace ×
method × store for the cache metrics.

## Metrics

### API calls

Labeled `account_id`, `region`, `resource_type`, `method` — `method` being the AWS API
call (`DescribeInstances`) or the repository method that wraps it.

| Metric | Type | Meaning |
|---|---|---|
| `api_request_count` | Counter | AWS API requests made |
| `api_error_count` | Counter | requests that returned an error |
| `api_fetched_resources_count` | Gauge | resources returned |
| `repo_call_duration` | Histogram | time to complete a repository call, in seconds |

`api_request_count` counts *pages*, not calls: a paginated `List*All` increments once per
page, which is what makes it comparable with a per-request AWS bill.

### Rate limiter

Every request attempt waits for the client-side rate limiter (see `ratelimit/`).
Retries are included.

Labeled `account_id`, `region`, `aws_service`, `bucket`. `aws_service` is the SDK `ServiceID`;
it is not called `service` because Prometheus scrape targets commonly carry a `service`
label of their own (the Kubernetes Service), and the two would collide.
`region` is `global` for a service with one endpoint (IAM, Route 53, CloudFront, …).
`bucket` is the operation, a named bucket that several operations share, or `*` for the
service's shared bucket that every operation also draws from.

| Metric | Type | Meaning |
|---|---|---|
| `api_rate_limit_request_count` | Counter | request attempts that took a token from the bucket |
| `api_rate_limit_rps` | Gauge | sustained rate the bucket allows: documented quota × share |
| `api_rate_limit_burst` | Gauge | requests the bucket allows at once: documented burst × share |
| `api_rate_limit_quota_rps` | Gauge | the documented AWS quota behind the bucket |

`rate(api_rate_limit_request_count[5m]) / api_rate_limit_rps` is the bucket's use of what
the limiter allows. Near 1 means requests are queueing behind the limiter.

Labeled `account_id`, `region`, `aws_service`, `operation`, with `region` set the same way as
above:

| Metric | Type | Meaning |
|---|---|---|
| `api_rate_limit_wait_count` | Counter | attempts that waited more than 1ms for a token |
| `api_rate_limit_wait_seconds` | Counter | total time attempts waited |
| `api_throttled_count` | Counter | attempts AWS rejected as throttled |

`api_throttled_count` is recorded even with no limiter installed, with the client's own
region. A throttle under the limiter means that something else in the account uses the
same quota, or that the documented limit in the table is wrong. To compare it with the
bucket metrics, sum both by `account_id`, `region` and `aws_service`. The throttle counter
has no `bucket` label.

The bucket gauges and the request counter are per process, not per limiter. A client
given its own limiter (`Client.WithRateLimiter`) for an account the default limiter also
serves writes the same series. The gauges then show whichever bucket was created last,
and the counter sums both. Use one limiter per account if you rely on these metrics.

### Resource fetching

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `resources_pool_resource_count` | Gauge | `account_id`, `region`, `resource_type` | resources held in the resource pool |
| `resources_observer_execution_count` | Gauge | `resource_type` | observer executions |
| `resources_resource_queue_full_count` | Counter | `resource_type` | resources **dropped** because the provider's channel was full |

`resources_resource_queue_full_count` is the one to alert on: a non-zero value means the
fetcher discarded resources, so any report built from that run is silently incomplete.

### Cache

Labeled `ns`, `name`, `store` — the namespace (`<accountID>:<region>:<service>`), the
cache key's method name, and which handler answered (in-memory or file). `name` is the
key without the parameter hash that `cache.Key` appends (`ListInstancesByInput`, not
`ListInstancesByInput-<hash>`). With the hash, every distinct call would add a series.

| Metric | Type | Meaning |
|---|---|---|
| `resources_resource_cache_read_count` | Counter | cache reads attempted |
| `resources_resource_cache_write_count` | Counter | cache writes |
| `resources_resource_cache_hits` | Counter | reads served from cache |
| `resources_resource_cache_error_count` | Counter | cache read/write errors |

Hit rate is `cache_hits / cache_read_count`. A rate near zero with a healthy write count
usually means the cache key changes every call — the classic cause being a query window
that ends at `now` rather than on a rounded boundary.

Reads fan across handlers in order and stop at the first hit, so a file-handler read is
only attempted after the in-memory handler misses. That makes per-`store` hit rates
asymmetric by design, not by fault.

## Reading the numbers

Resource collection is bursty: a read cycle runs, then the counters stay flat until the
next one. Any panel built on these must use a rate window wider than the gap between
cycles, or the ratio of two zero rates yields no sample and the panel shows gaps rather
than a flat line.
