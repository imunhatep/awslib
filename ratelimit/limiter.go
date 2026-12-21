package ratelimit

import (
	"context"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsmiddleware "github.com/aws/aws-sdk-go-v2/aws/middleware"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/aws/smithy-go/middleware"
	"github.com/go-errors/errors"
	"github.com/imunhatep/awslib/metrics"
	"golang.org/x/time/rate"
)

// MiddlewareID is the ID of the rate-limit step in the SDK middleware stack.
const MiddlewareID = "AwslibRateLimit"

// globalRegion stands in for the region in the bucket key of a Global service.
const globalRegion = "global"

// sharedBucket names the bucket every operation of a service draws from.
const sharedBucket = "*"

// Limiter holds one token bucket per (account, region, service, bucket) and makes
// each request attempt wait for a token. It is safe for concurrent use, and one
// Limiter should be shared by every client of a process: the quota it protects is
// the account's, so two limiters would each take their share of it.
type Limiter struct {
	cfg Config

	mu      sync.Mutex
	buckets map[string]*rate.Limiter
}

// New returns a Limiter for cfg. Zero Fallback and nil Limits take the defaults.
func New(cfg Config) (*Limiter, error) {
	if cfg.Fallback.isZero() {
		cfg.Fallback = DefaultFallback
	}

	if cfg.Limits == nil {
		cfg.Limits = DefaultLimits()
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	return &Limiter{cfg: cfg, buckets: map[string]*rate.Limiter{}}, nil
}

// Config returns the configuration the limiter runs with.
func (l *Limiter) Config() Config {
	return l.cfg
}

// Wait blocks until a request to service/operation from account in region may be
// sent, or ctx is done. A nil Limiter never waits.
func (l *Limiter) Wait(ctx context.Context, account, region, service, operation string) error {
	if l == nil {
		return nil
	}

	limit, shared, scope := l.cfg.limitFor(service, operation)
	if scope == Global {
		region = globalRegion
	}

	start := time.Now()

	if shared != nil {
		if err := l.take(ctx, account, region, service, sharedBucket, *shared); err != nil {
			return err
		}
	}

	if !limit.Unlimited {
		name := limit.Bucket
		if name == "" {
			name = operation
		}

		if err := l.take(ctx, account, region, service, name, limit); err != nil {
			return err
		}
	}

	if waited := time.Since(start); waited >= time.Millisecond {
		labels := map[string]string{"account_id": account, "region": region, "aws_service": service, "operation": operation}
		metrics.AwsRateLimitWaits.With(labels).Inc()
		metrics.AwsRateLimitWaitSeconds.With(labels).Add(waited.Seconds())
	}

	return nil
}

// bucketRegion is the region the buckets of service/operation are keyed and labelled
// by: "global" for a Global service, region otherwise. The throttle counter uses it
// too, so it joins the bucket metrics. A nil Limiter has no table and keeps region.
func (l *Limiter) bucketRegion(region, service, operation string) string {
	if l == nil {
		return region
	}

	if _, _, scope := l.cfg.limitFor(service, operation); scope == Global {
		return globalRegion
	}

	return region
}

// take waits for a token from one bucket and counts the request against it.
func (l *Limiter) take(ctx context.Context, account, region, service, name string, limit Limit) error {
	if err := l.bucket(account, region, service, name, limit).Wait(ctx); err != nil {
		return errors.New(err)
	}

	metrics.AwsRateLimitRequests.With(bucketLabels(account, region, service, name)).Inc()

	return nil
}

// bucket returns the token bucket for one key, creating it at the configured share
// of limit. A new bucket publishes its limits, so every bucket that has seen a
// request has them next to its request count.
func (l *Limiter) bucket(account, region, service, name string, limit Limit) *rate.Limiter {
	key := strings.Join([]string{account, region, service, name}, "|")

	l.mu.Lock()
	defer l.mu.Unlock()

	if bucket, ok := l.buckets[key]; ok {
		return bucket
	}

	rps, burst := effective(limit, l.cfg.Share)
	bucket := rate.NewLimiter(rate.Limit(rps), burst)
	l.buckets[key] = bucket

	labels := bucketLabels(account, region, service, name)
	metrics.AwsRateLimitRPS.With(labels).Set(rps)
	metrics.AwsRateLimitBurst.With(labels).Set(float64(burst))
	metrics.AwsRateLimitQuotaRPS.With(labels).Set(limit.RPS)

	return bucket
}

func bucketLabels(account, region, service, name string) map[string]string {
	return map[string]string{"account_id": account, "region": region, "aws_service": service, "bucket": name}
}

// effective scales a documented limit by share. The burst never drops below one,
// or no request could ever be sent.
func effective(limit Limit, share float64) (float64, int) {
	burst := limit.Burst
	if burst <= 0 {
		burst = int(math.Ceil(limit.RPS))
	}

	return limit.RPS * share, max(1, int(math.Floor(float64(burst)*share)))
}

// Middleware returns an SDK API option that makes every request attempt of a
// client wait for the limiter. account and region are read per request, so a
// client may learn its account after it was built.
//
// The step goes into the Finalize phase after the retry middleware, so each
// attempt waits, not only the first: retries draw from the same quota as the
// request they repeat.
func Middleware(limiter func() *Limiter, account, region func() string) func(*middleware.Stack) error {
	return func(stack *middleware.Stack) error {
		step := middleware.FinalizeMiddlewareFunc(MiddlewareID, func(
			ctx context.Context, in middleware.FinalizeInput, next middleware.FinalizeHandler,
		) (middleware.FinalizeOutput, middleware.Metadata, error) {
			service, operation := awsmiddleware.GetServiceID(ctx), awsmiddleware.GetOperationName(ctx)

			if err := limiter().Wait(ctx, account(), region(), service, operation); err != nil {
				return middleware.FinalizeOutput{}, middleware.Metadata{}, err
			}

			out, metadata, err := next.HandleFinalize(ctx, in)
			if err != nil && isThrottle(err) {
				metrics.AwsApiThrottled.With(map[string]string{
					"account_id": account(), "region": limiter().bucketRegion(region(), service, operation),
					"aws_service": service, "operation": operation,
				}).Inc()
			}

			return out, metadata, err
		})

		if _, ok := stack.Finalize.Get("Retry"); ok {
			return stack.Finalize.Insert(step, "Retry", middleware.After)
		}

		return stack.Finalize.Add(step, middleware.After)
	}
}

// isThrottle reports an error AWS returned because a quota was exhausted, by the
// codes the SDK retryer treats as throttling. Counted whether or not a limiter is
// installed: a throttle under the limiter means the account's quota is used up by
// something else as well, or the documented limit in the table is wrong.
func isThrottle(err error) bool {
	return retry.IsErrorThrottles(retry.DefaultThrottles).IsErrorThrottle(err) == aws.TrueTernary
}

var defaultLimiter atomic.Pointer[Limiter]

func init() {
	limiter, err := New(DefaultConfig())
	if err != nil {
		panic(err) // the built-in table is invalid: a bug, caught by the tests
	}

	defaultLimiter.Store(limiter)
}

// Default returns the process-wide limiter every client uses unless given its own.
// It is nil after SetDefault(nil), which disables rate limiting.
func Default() *Limiter {
	return defaultLimiter.Load()
}

// SetDefault replaces the process-wide limiter. Call it once at startup, before
// clients make requests; requests already waiting keep the old limiter. nil
// disables client-side rate limiting.
func SetDefault(limiter *Limiter) {
	defaultLimiter.Store(limiter)
}
