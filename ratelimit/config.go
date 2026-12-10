// Package ratelimit keeps every AWS API call awslib makes below a share of the
// request quota AWS documents for it.
//
// AWS API quotas are per account (and, for regional services, per region), and
// every caller in the account draws from the same bucket: the account owner's own
// workloads, Terraform, consoles and this library. A scan that calls an API as fast
// as the SDK allows takes the whole quota for as long as it runs, and the owner's
// workloads are throttled for that time. Retries do not help them, because a retry
// competes for the same exhausted bucket. That is what happened with EMR Serverless
// GetJobRun: one GetJobRun per job run, back to back, starved the account's own job
// orchestration.
//
// The Limiter waits before every request attempt, retries included, so the library
// never asks for more than Config.Share of a documented quota. Limits are expressed
// as a token bucket, the way AWS documents them: a sustained rate (refill per second)
// and a burst (bucket capacity). Requests per minute are RPS/60.
package ratelimit

import (
	"strings"

	"github.com/go-errors/errors"
)

// DefaultShare is the fraction of a documented quota the library may use: half,
// leaving the other half to everything else in the account.
const DefaultShare = 0.5

// Scope says which requests share a bucket.
type Scope int

const (
	// Regional quotas are per account per region, the common case.
	Regional Scope = iota
	// Global quotas are per account across all regions: the service has one
	// endpoint (IAM, Route 53, CloudFront, Organizations, …), so every regional
	// client of the account hits the same quota.
	Global
)

// Limit is one documented quota.
type Limit struct {
	// RPS is the sustained rate: the bucket refill, in requests per second.
	RPS float64
	// Burst is the bucket capacity. Zero means the documentation gives no burst;
	// the rate is used as the burst then, rounded up.
	Burst int
	// Bucket names a bucket that several operations share, e.g. ECS "cluster-read"
	// for ListClusters and DescribeClusters. Empty means the operation has its own.
	Bucket string
	// Unlimited exempts the operation, e.g. a data-plane call the control-plane
	// quota does not cover.
	Unlimited bool
}

func (l Limit) isZero() bool {
	return l.RPS == 0 && l.Burst == 0 && !l.Unlimited
}

// Service holds the documented quotas of one AWS service, keyed in Table by the
// SDK's service ID (the ServiceID constant of the SDK package, e.g. "EMR Serverless").
type Service struct {
	// Scope of every bucket of the service.
	Scope Scope
	// Shared is a bucket every request to the service draws from as well as its
	// per-operation bucket, e.g. the RDS account bucket or the Route 53
	// account-level bucket.
	Shared *Limit
	// Read applies to read operations (Describe*, Get*, List*, Search*, Lookup*)
	// that Operations does not list. Zero falls back to Config.Fallback, unless
	// Shared is set: then the shared bucket is the only documented limit.
	Read Limit
	// Write applies to every other operation not in Operations, with the same
	// zero-value rule as Read.
	Write Limit
	// Operations holds per-operation quotas, by SDK operation name.
	Operations map[string]Limit
}

// Table maps an SDK service ID to its documented quotas.
type Table map[string]Service

// Config configures a Limiter.
type Config struct {
	// Share is the fraction of each documented quota the library may use, in
	// (0, 1]. DefaultShare unless set.
	Share float64
	// Fallback is the quota assumed for an operation AWS documents no limit for,
	// before Share is applied. Undocumented does not mean unlimited — those
	// services throttle too, they just do not publish the number — so the
	// library stays conservative there.
	Fallback Limit
	// Limits are the documented quotas. DefaultLimits unless set; a caller can
	// start from DefaultLimits() and override entries.
	Limits Table
}

// DefaultFallback is the quota assumed for an undocumented operation: 10 requests
// per second, burst 20, so 5 and 10 at the default share.
var DefaultFallback = Limit{RPS: 10, Burst: 20}

// DefaultConfig is the configuration of the package default limiter.
func DefaultConfig() Config {
	return Config{
		Share:    DefaultShare,
		Fallback: DefaultFallback,
		Limits:   DefaultLimits(),
	}
}

// Validate reports a configuration a Limiter cannot run with.
func (c Config) Validate() error {
	if c.Share <= 0 || c.Share > 1 {
		return errors.Errorf("rate limit share must be in (0, 1], got %v", c.Share)
	}

	if !c.Fallback.Unlimited && c.Fallback.RPS <= 0 {
		return errors.Errorf("rate limit fallback needs a positive RPS, got %v", c.Fallback.RPS)
	}

	return nil
}

// limitFor resolves the per-operation limit of a request, and whether the shared
// service bucket applies too.
func (c Config) limitFor(service, operation string) (Limit, *Limit, Scope) {
	svc, ok := c.Limits[service]
	if !ok {
		return c.Fallback, nil, Regional
	}

	if limit, ok := svc.Operations[operation]; ok {
		return limit, svc.Shared, svc.Scope
	}

	byKind := svc.Write
	if isRead(operation) {
		byKind = svc.Read
	}

	switch {
	case !byKind.isZero():
		return byKind, svc.Shared, svc.Scope
	case svc.Shared != nil:
		// the shared bucket is the only documented limit
		return Limit{Unlimited: true}, svc.Shared, svc.Scope
	default:
		return c.Fallback, nil, svc.Scope
	}
}

var readPrefixes = []string{"Describe", "Get", "List", "Search", "Lookup", "Select", "BatchGet"}

func isRead(operation string) bool {
	for _, prefix := range readPrefixes {
		if strings.HasPrefix(operation, prefix) {
			return true
		}
	}

	return false
}
