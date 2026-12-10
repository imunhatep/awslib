package ratelimit

import (
	"context"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/athena"
	"github.com/aws/aws-sdk-go-v2/service/cloudfront"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/costexplorer"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	"github.com/aws/aws-sdk-go-v2/service/emr"
	"github.com/aws/aws-sdk-go-v2/service/emrserverless"
	"github.com/aws/aws-sdk-go-v2/service/health"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	"github.com/aws/aws-sdk-go-v2/service/pricing"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	"github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	"github.com/aws/aws-sdk-go-v2/service/route53domains"
	"github.com/aws/aws-sdk-go-v2/service/savingsplans"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/servicequotas"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/aws-sdk-go-v2/service/wafv2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The table is keyed by the service ID the SDK puts on the request context. A key
// that matches no SDK ServiceID never applies: its service silently falls back.
func TestDefaultLimitsKeyedBySdkServiceID(t *testing.T) {
	sdkIDs := map[string]bool{
		athena.ServiceID: true, cloudfront.ServiceID: true, cloudtrail.ServiceID: true,
		cloudwatch.ServiceID: true, cloudwatchlogs.ServiceID: true, costexplorer.ServiceID: true,
		ec2.ServiceID: true, ecs.ServiceID: true, elasticloadbalancingv2.ServiceID: true,
		emr.ServiceID: true, emrserverless.ServiceID: true, health.ServiceID: true,
		iam.ServiceID: true, kms.ServiceID: true, lambda.ServiceID: true, pricing.ServiceID: true,
		rds.ServiceID: true, resourcegroupstaggingapi.ServiceID: true, route53.ServiceID: true,
		route53domains.ServiceID: true, savingsplans.ServiceID: true, secretsmanager.ServiceID: true,
		servicequotas.ServiceID: true, sns.ServiceID: true, sts.ServiceID: true, wafv2.ServiceID: true,
		// not a dependency of this module; the ID of aws-sdk-go-v2/service/organizations
		"Organizations": true,
	}

	for service := range DefaultLimits() {
		assert.True(t, sdkIDs[service], "%q is not an SDK ServiceID", service)
	}
}

func TestDefaultLimitsAreUsable(t *testing.T) {
	require.NoError(t, DefaultConfig().Validate())

	check := func(service, name string, limit Limit) {
		if limit.Unlimited || limit.isZero() {
			return
		}
		assert.Greater(t, limit.RPS, 0.0, "%s %s", service, name)
		assert.GreaterOrEqual(t, limit.Burst, 0, "%s %s", service, name)
	}

	for service, svc := range DefaultLimits() {
		if svc.Shared != nil {
			check(service, "shared", *svc.Shared)
		}
		check(service, "read", svc.Read)
		check(service, "write", svc.Write)
		for op, limit := range svc.Operations {
			check(service, op, limit)
		}
	}
}

func TestDefaultLimitsIsAFreshCopy(t *testing.T) {
	DefaultLimits()["EC2"].Operations["DescribeVolumes"] = Limit{RPS: 1}

	assert.Equal(t, 10.0, DefaultLimits()["EC2"].Operations["DescribeVolumes"].RPS)
}

func TestConfigValidate(t *testing.T) {
	for _, share := range []float64{0, -0.1, 1.01} {
		cfg := DefaultConfig()
		cfg.Share = share
		assert.Error(t, cfg.Validate(), "share %v", share)
	}

	cfg := DefaultConfig()
	cfg.Share = 1
	assert.NoError(t, cfg.Validate())

	cfg.Fallback = Limit{RPS: 0, Burst: 5}
	assert.Error(t, cfg.Validate())
}

func TestEffectiveAppliesShare(t *testing.T) {
	rps, burst := effective(Limit{RPS: 10, Burst: 50}, DefaultShare)
	assert.Equal(t, 5.0, rps)
	assert.Equal(t, 25, burst)

	// no documented burst: the rate is the burst
	rps, burst = effective(Limit{RPS: 30}, DefaultShare)
	assert.Equal(t, 15.0, rps)
	assert.Equal(t, 15, burst)

	// never a zero burst, or nothing could be sent
	rps, burst = effective(Limit{RPS: 0.5, Burst: 1}, DefaultShare)
	assert.Equal(t, 0.25, rps)
	assert.Equal(t, 1, burst)
}

func TestLimitFor(t *testing.T) {
	cfg := DefaultConfig()

	t.Run("listed operation", func(t *testing.T) {
		limit, shared, scope := cfg.limitFor("EMR Serverless", "GetJobRun")
		assert.Equal(t, Limit{RPS: 10, Burst: 50}, limit)
		assert.Nil(t, shared)
		assert.Equal(t, Regional, scope)
	})

	t.Run("read and write defaults", func(t *testing.T) {
		limit, _, _ := cfg.limitFor("EC2", "DescribeVpcs")
		assert.Equal(t, Limit{RPS: 20, Burst: 100}, limit)

		limit, _, _ = cfg.limitFor("EC2", "AttachVolume")
		assert.Equal(t, Limit{RPS: 5, Burst: 50}, limit)
	})

	t.Run("shared bucket only", func(t *testing.T) {
		limit, shared, _ := cfg.limitFor("RDS", "DescribeDBInstances")
		assert.True(t, limit.Unlimited)
		require.NotNil(t, shared)
		assert.Equal(t, Limit{RPS: 12, Burst: 300}, *shared)
	})

	t.Run("per-action and account bucket", func(t *testing.T) {
		limit, shared, scope := cfg.limitFor("Route 53", "ListTagsForResource")
		assert.Equal(t, Limit{RPS: 10, Burst: 50}, limit)
		require.NotNil(t, shared)
		assert.Equal(t, Global, scope)
	})

	t.Run("undocumented service", func(t *testing.T) {
		limit, shared, scope := cfg.limitFor("Glue", "GetTables")
		assert.Equal(t, DefaultFallback, limit)
		assert.Nil(t, shared)
		assert.Equal(t, Regional, scope)
	})

	t.Run("undocumented global service keeps its scope", func(t *testing.T) {
		limit, _, scope := cfg.limitFor("IAM", "ListRoleTags")
		assert.Equal(t, DefaultFallback, limit)
		assert.Equal(t, Global, scope)
	})
}

// testLimiter has one service with a 20 rps, burst 1 limit, so at the default
// share a request every 100ms.
func testLimiter(t *testing.T, svc Service) *Limiter {
	t.Helper()

	limiter, err := New(Config{Share: DefaultShare, Limits: Table{"Test": svc}})
	require.NoError(t, err)

	return limiter
}

func elapsed(t *testing.T, n int, call func() error) time.Duration {
	t.Helper()

	start := time.Now()
	for range n {
		require.NoError(t, call())
	}

	return time.Since(start)
}

func TestWaitHoldsTheShareOfTheRate(t *testing.T) {
	limiter := testLimiter(t, Service{Read: Limit{RPS: 20, Burst: 1}})
	ctx := context.Background()

	// burst 1, then 10 rps: 4 calls need at least 3 intervals of 100ms
	took := elapsed(t, 4, func() error { return limiter.Wait(ctx, "111", "eu-central-1", "Test", "GetThing") })
	assert.GreaterOrEqual(t, took, 280*time.Millisecond)
}

func TestBucketsAreScopedByAccountRegionAndOperation(t *testing.T) {
	limiter := testLimiter(t, Service{Read: Limit{RPS: 20, Burst: 1}})
	ctx := context.Background()

	// every call hits a different bucket, so none waits
	calls := [][4]string{
		{"111", "eu-central-1", "Test", "GetThing"},
		{"222", "eu-central-1", "Test", "GetThing"},
		{"111", "eu-west-1", "Test", "GetThing"},
		{"111", "eu-central-1", "Test", "ListThings"},
	}

	i := 0
	took := elapsed(t, len(calls), func() error {
		c := calls[i]
		i++
		return limiter.Wait(ctx, c[0], c[1], c[2], c[3])
	})
	assert.Less(t, took, 50*time.Millisecond)
}

func TestGlobalScopeSharesOneBucketAcrossRegions(t *testing.T) {
	limiter := testLimiter(t, Service{Scope: Global, Read: Limit{RPS: 20, Burst: 1}})
	ctx := context.Background()

	regions := []string{"eu-central-1", "eu-west-1", "us-east-1", "ap-southeast-2"}
	i := 0
	took := elapsed(t, len(regions), func() error {
		region := regions[i]
		i++
		return limiter.Wait(ctx, "111", region, "Test", "ListUsers")
	})
	assert.GreaterOrEqual(t, took, 280*time.Millisecond)
}

func TestSharedBucketSpansOperations(t *testing.T) {
	limiter := testLimiter(t, Service{Shared: &Limit{RPS: 20, Burst: 1}})
	ctx := context.Background()

	ops := []string{"DescribeA", "DescribeB", "DescribeC", "DescribeD"}
	i := 0
	took := elapsed(t, len(ops), func() error {
		op := ops[i]
		i++
		return limiter.Wait(ctx, "111", "eu-central-1", "Test", op)
	})
	assert.GreaterOrEqual(t, took, 280*time.Millisecond)
}

func TestNamedBucketSpansOperations(t *testing.T) {
	limiter := testLimiter(t, Service{Operations: map[string]Limit{
		"ListClusters":     {RPS: 20, Burst: 1, Bucket: "cluster-read"},
		"DescribeClusters": {RPS: 20, Burst: 1, Bucket: "cluster-read"},
	}})
	ctx := context.Background()

	ops := []string{"ListClusters", "DescribeClusters", "ListClusters", "DescribeClusters"}
	i := 0
	took := elapsed(t, len(ops), func() error {
		op := ops[i]
		i++
		return limiter.Wait(ctx, "111", "eu-central-1", "Test", op)
	})
	assert.GreaterOrEqual(t, took, 280*time.Millisecond)
}

func TestUnlimitedOperationNeverWaits(t *testing.T) {
	limiter := testLimiter(t, Service{Operations: map[string]Limit{"Invoke": {Unlimited: true}}})
	ctx := context.Background()

	took := elapsed(t, 50, func() error { return limiter.Wait(ctx, "111", "eu-central-1", "Test", "Invoke") })
	assert.Less(t, took, 50*time.Millisecond)
}

func TestWaitStopsWithTheContext(t *testing.T) {
	limiter := testLimiter(t, Service{Read: Limit{RPS: 0.2, Burst: 1}})

	require.NoError(t, limiter.Wait(context.Background(), "111", "eu-central-1", "Test", "GetThing"))

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	assert.Error(t, limiter.Wait(ctx, "111", "eu-central-1", "Test", "GetThing"))
}

func TestNilLimiterNeverWaits(t *testing.T) {
	var limiter *Limiter

	assert.NoError(t, limiter.Wait(context.Background(), "111", "eu-central-1", "EC2", "DescribeVolumes"))
}

func TestDefaultLimiterIsInstalledAndReplaceable(t *testing.T) {
	original := Default()
	require.NotNil(t, original)
	assert.Equal(t, DefaultShare, original.Config().Share)

	t.Cleanup(func() { SetDefault(original) })

	SetDefault(nil)
	assert.Nil(t, Default())
}
